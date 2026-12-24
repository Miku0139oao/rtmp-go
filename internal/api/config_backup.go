package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"rtmp-relay/internal/alert"
	"rtmp-relay/internal/db"
	"rtmp-relay/internal/rtmp"
)

const (
	configSchemaVersion  = 1
	configImportMaxBytes = 1 << 20

	maxBackupUsers      = 1000
	maxBackupStreamKeys = 5000
	maxBackupRelays     = 5000
	maxBackupBindings   = 20000
)

// backupUser is a user account exported without its password hash. Imported
// new users have no usable password until an admin sets one.
type backupUser struct {
	Username string `json:"username"`
	Role     string `json:"role"`
	IsActive bool   `json:"is_active"`
}

type backupStreamKey struct {
	Owner         string `json:"owner"`
	AppName       string `json:"app_name"`
	Title         string `json:"title"`
	IsEnabled     bool   `json:"is_enabled"`
	RecordEnabled bool   `json:"record_enabled"`
}

type backupRelay struct {
	Owner     string `json:"owner"`
	Platform  string `json:"platform"`
	Name      string `json:"name"`
	RTMPURL   string `json:"rtmp_url"`
	IsEnabled bool   `json:"is_enabled"`
	IsOneTime bool   `json:"is_one_time"`
	// CandidateStreamKey is the shared target's candidate (preferred) stream
	// key, when one is set. It must also appear in bindings for this relay.
	CandidateStreamKey *backupStreamKeyRef `json:"candidate_stream_key,omitempty"`
}

type backupStreamKeyRef struct {
	Owner   string `json:"owner"`
	AppName string `json:"app_name"`
	Title   string `json:"title"`
}

type backupRelayRef struct {
	Owner    string `json:"owner"`
	Platform string `json:"platform"`
	Name     string `json:"name"`
}

type backupBinding struct {
	StreamKey backupStreamKeyRef `json:"stream_key"`
	Relay     backupRelayRef     `json:"relay"`
	// IsEnabled is the persistent per-key relay switch
	// (stream_key_relays.is_enabled). Nil (omitted in older exports) carries no
	// switch intent: a newly created binding defaults to enabled, while an
	// existing binding keeps its stored switch.
	IsEnabled *bool `json:"is_enabled"`
}

// backupBindingEnabled resolves a backup binding's persistent switch for a
// newly created binding, defaulting to true when a legacy export omits it.
// Existing bindings ignore a nil value and keep their stored switch instead.
func backupBindingEnabled(b backupBinding) bool {
	return b.IsEnabled == nil || *b.IsEnabled
}

func boolPtr(v bool) *bool { return &v }

type backupWebhook struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	ChatID    string   `json:"chat_id,omitempty"`
	Events    []string `json:"events"`
	IsEnabled bool     `json:"is_enabled"`
}

type configExport struct {
	SchemaVersion int               `json:"schema_version"`
	ExportedAt    time.Time         `json:"exported_at"`
	OmittedFields []string          `json:"omitted_fields"`
	Users         []backupUser      `json:"users"`
	StreamKeys    []backupStreamKey `json:"stream_keys"`
	Relays        []backupRelay     `json:"relays"`
	Bindings      []backupBinding   `json:"bindings"`
	Webhooks      []backupWebhook   `json:"webhooks"`
}

var configOmittedFields = []string{
	"users.password_hash",
	"stream_keys.stream_key",
	"relays.stream_secret",
	"relays.rtmp_url_userinfo",
	"relays.rtmp_url_query",
	"webhooks.url",
	"webhooks.secret",
	"webhooks.bot_token",
}

// sanitizeRelayURLForExport returns the base relay URL without embedded
// userinfo, query string or fragment. Relay URLs may carry query tokens (and
// occasionally credentials) that the relay pipeline treats as secrets, so the
// export only includes the non-secret base and import preserves any hidden
// parts stored on an existing relay when the base is unchanged.
func sanitizeRelayURLForExport(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	return u.String()
}

func relayURLHasEmbeddedSecrets(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != ""
}

// mergeRelayRTMPURL keeps an existing relay's hidden URL parts (userinfo,
// query, fragment) when the imported base URL is identical to the redacted
// exported base; otherwise the imported base replaces the stored URL.
func mergeRelayRTMPURL(existing, incoming string) string {
	if existing != "" && sanitizeRelayURLForExport(existing) == incoming {
		return existing
	}
	return incoming
}

func backupKeyIdentity(owner, app, title string) string {
	return owner + "\x00" + app + "\x00" + title
}

func backupKeyRefIdentity(ref backupStreamKeyRef) string {
	return backupKeyIdentity(ref.Owner, ref.AppName, ref.Title)
}

func backupRelayIdentity(owner, platform, name string) string {
	return owner + "\x00" + platform + "\x00" + name
}

func backupRelayRefIdentity(ref backupRelayRef) string {
	return backupRelayIdentity(ref.Owner, ref.Platform, ref.Name)
}

// handleExportConfig serves GET /api/v1/config/export with a JSON backup that
// omits every secret field (stream keys, relay secrets, webhook URLs/secrets/
// bot tokens and password hashes).
func (rt *Router) handleExportConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	users, err := rt.db.ListUsers(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to export users")
		return
	}
	keys, err := rt.db.ListStreamKeys(ctx, nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to export stream keys")
		return
	}
	relays, err := rt.db.ListRelayTargets(ctx, nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to export relays")
		return
	}
	webhooks, err := rt.db.ListWebhooks(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to export webhooks")
		return
	}
	bindings, err := rt.db.ListRelayBindingStates(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to export bindings")
		return
	}

	usernameByID := make(map[int64]string, len(users))
	export := configExport{
		SchemaVersion: configSchemaVersion,
		ExportedAt:    time.Now().UTC(),
		OmittedFields: append([]string(nil), configOmittedFields...),
		Users:         make([]backupUser, 0, len(users)),
		StreamKeys:    make([]backupStreamKey, 0, len(keys)),
		Relays:        make([]backupRelay, 0, len(relays)),
		Bindings:      make([]backupBinding, 0),
		Webhooks:      make([]backupWebhook, 0, len(webhooks)),
	}
	for _, u := range users {
		usernameByID[u.ID] = u.Username
		export.Users = append(export.Users, backupUser{Username: u.Username, Role: u.Role, IsActive: u.IsActive})
	}
	keyRefs := make(map[int64]backupStreamKeyRef, len(keys))
	for _, k := range keys {
		owner := k.Username
		if owner == "" {
			owner = usernameByID[k.UserID]
		}
		ref := backupStreamKeyRef{Owner: owner, AppName: k.AppName, Title: k.Title}
		keyRefs[k.ID] = ref
		export.StreamKeys = append(export.StreamKeys, backupStreamKey{
			Owner: owner, AppName: k.AppName, Title: k.Title,
			IsEnabled: k.IsEnabled, RecordEnabled: k.RecordEnabled,
		})
	}
	relayRefs := make(map[int64]backupRelayRef, len(relays))
	for _, t := range relays {
		owner := usernameByID[t.UserID]
		relayRefs[t.ID] = backupRelayRef{Owner: owner, Platform: t.Platform, Name: t.Name}
		br := backupRelay{
			Owner: owner, Platform: t.Platform, Name: t.Name, RTMPURL: sanitizeRelayURLForExport(t.RTMPURL),
			IsEnabled: t.IsEnabled, IsOneTime: t.IsOneTime,
		}
		if t.PreferredStreamKeyID != nil {
			if ref, ok := keyRefs[*t.PreferredStreamKeyID]; ok {
				refCopy := ref
				br.CandidateStreamKey = &refCopy
			}
		}
		export.Relays = append(export.Relays, br)
	}
	relayIDs := make([]int64, 0, len(bindings))
	for id := range bindings {
		relayIDs = append(relayIDs, id)
	}
	sort.Slice(relayIDs, func(i, j int) bool { return relayIDs[i] < relayIDs[j] })
	for _, relayID := range relayIDs {
		relayRef, ok := relayRefs[relayID]
		if !ok {
			continue
		}
		for _, b := range bindings[relayID] {
			keyRef, ok := keyRefs[b.StreamKeyID]
			if !ok {
				continue
			}
			export.Bindings = append(export.Bindings, backupBinding{
				StreamKey: keyRef, Relay: relayRef, IsEnabled: boolPtr(b.IsEnabled),
			})
		}
	}
	for _, wh := range webhooks {
		events := append([]string(nil), wh.Events...)
		if events == nil {
			events = []string{}
		}
		export.Webhooks = append(export.Webhooks, backupWebhook{
			Name: wh.Name, Kind: wh.Kind, ChatID: wh.ChatID, Events: events, IsEnabled: wh.IsEnabled,
		})
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "rtmp-relay-config-"+time.Now().UTC().Format("20060102-150405Z")+".json"))
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(export)
}

// normalizeBackupConfig trims string fields and normalizes stream key app
// names so validation and matching use canonical values.
func normalizeBackupConfig(cfg *configExport) {
	for i := range cfg.Users {
		cfg.Users[i].Username = strings.TrimSpace(cfg.Users[i].Username)
		cfg.Users[i].Role = strings.ToLower(strings.TrimSpace(cfg.Users[i].Role))
	}
	for i := range cfg.StreamKeys {
		cfg.StreamKeys[i].Owner = strings.TrimSpace(cfg.StreamKeys[i].Owner)
		cfg.StreamKeys[i].AppName = db.NormalizeApp(strings.TrimSpace(cfg.StreamKeys[i].AppName))
		cfg.StreamKeys[i].Title = strings.TrimSpace(cfg.StreamKeys[i].Title)
	}
	for i := range cfg.Relays {
		cfg.Relays[i].Owner = strings.TrimSpace(cfg.Relays[i].Owner)
		cfg.Relays[i].Platform = strings.ToLower(strings.TrimSpace(cfg.Relays[i].Platform))
		cfg.Relays[i].Name = strings.TrimSpace(cfg.Relays[i].Name)
		cfg.Relays[i].RTMPURL = strings.TrimSpace(cfg.Relays[i].RTMPURL)
		if c := cfg.Relays[i].CandidateStreamKey; c != nil {
			c.Owner = strings.TrimSpace(c.Owner)
			c.AppName = db.NormalizeApp(strings.TrimSpace(c.AppName))
			c.Title = strings.TrimSpace(c.Title)
		}
	}
	for i := range cfg.Bindings {
		cfg.Bindings[i].StreamKey.Owner = strings.TrimSpace(cfg.Bindings[i].StreamKey.Owner)
		cfg.Bindings[i].StreamKey.AppName = db.NormalizeApp(strings.TrimSpace(cfg.Bindings[i].StreamKey.AppName))
		cfg.Bindings[i].StreamKey.Title = strings.TrimSpace(cfg.Bindings[i].StreamKey.Title)
		cfg.Bindings[i].Relay.Owner = strings.TrimSpace(cfg.Bindings[i].Relay.Owner)
		cfg.Bindings[i].Relay.Platform = strings.ToLower(strings.TrimSpace(cfg.Bindings[i].Relay.Platform))
		cfg.Bindings[i].Relay.Name = strings.TrimSpace(cfg.Bindings[i].Relay.Name)
	}
	for i := range cfg.Webhooks {
		cfg.Webhooks[i].Name = strings.TrimSpace(cfg.Webhooks[i].Name)
		cfg.Webhooks[i].Kind = strings.ToLower(strings.TrimSpace(cfg.Webhooks[i].Kind))
		cfg.Webhooks[i].ChatID = strings.TrimSpace(cfg.Webhooks[i].ChatID)
	}
}

// validateBackupConfig performs structural and field validation on an
// imported config before any database writes or diff planning.
func (rt *Router) validateBackupConfig(cfg *configExport) []string {
	errs := make([]string, 0)
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Sprintf(format, args...))
	}
	if cfg.SchemaVersion != configSchemaVersion {
		add("schema_version must be %d", configSchemaVersion)
		return errs
	}
	if len(cfg.Users) > maxBackupUsers {
		add("too many users (max %d)", maxBackupUsers)
	}
	if len(cfg.StreamKeys) > maxBackupStreamKeys {
		add("too many stream_keys (max %d)", maxBackupStreamKeys)
	}
	if len(cfg.Relays) > maxBackupRelays {
		add("too many relays (max %d)", maxBackupRelays)
	}
	if len(cfg.Bindings) > maxBackupBindings {
		add("too many bindings (max %d)", maxBackupBindings)
	}
	if len(cfg.Webhooks) > maxWebhooks {
		add("too many webhooks (max %d)", maxWebhooks)
	}
	userSet := make(map[string]bool, len(cfg.Users))
	for i, u := range cfg.Users {
		if msg := validateUsername(u.Username); msg != "" {
			add("users[%d]: %s", i, msg)
			continue
		}
		if !validRole(u.Role) {
			add("users[%d]: role must be 'admin' or 'user'", i)
		}
		if userSet[u.Username] {
			add("duplicate user %q", u.Username)
		}
		userSet[u.Username] = true
	}
	keyIDs := make(map[string]bool, len(cfg.StreamKeys))
	for i, k := range cfg.StreamKeys {
		if k.Owner == "" {
			add("stream_keys[%d]: owner is required", i)
		}
		if msg := validateAppName(k.AppName); msg != "" {
			add("stream_keys[%d]: %s", i, msg)
		}
		if msg := validateTitle(k.Title); msg != "" {
			add("stream_keys[%d]: %s", i, msg)
		}
		id := backupKeyIdentity(k.Owner, k.AppName, k.Title)
		keyIDs[id] = true
	}
	relayIDs := make(map[string]bool, len(cfg.Relays))
	for i, t := range cfg.Relays {
		if t.Owner == "" {
			add("relays[%d]: owner is required", i)
		}
		if !allowedPlatforms[t.Platform] {
			add("relays[%d]: platform must be one of douyin, bilibili, youtube, twitch, facebook, custom", i)
		}
		if n := utf8.RuneCountInString(t.Name); n < 1 || n > 64 {
			add("relays[%d]: name must be 1-64 characters", i)
		}
		id := backupRelayIdentity(t.Owner, t.Platform, t.Name)
		relayIDs[id] = true
		if len(t.RTMPURL) > 512 {
			add("relays[%d]: rtmp_url must be at most 512 characters", i)
		} else if err := rtmp.ValidateRTMPURL(t.RTMPURL); err != nil {
			add("relays[%d]: %s", i, err.Error())
		} else if relayURLHasEmbeddedSecrets(t.RTMPURL) {
			add("relays[%d]: rtmp_url must be the base URL without userinfo, query string or fragment; store query secrets in stream_secret", i)
		} else if !rt.opts.RelayAllowPrivateNetworks {
			if u, err := url.Parse(t.RTMPURL); err == nil {
				if err := rtmp.ValidateRelayHost(u.Hostname()); err != nil {
					add("relays[%d]: %s", i, err.Error())
				}
			}
		}
		if t.CandidateStreamKey != nil && !keyIDs[backupKeyRefIdentity(*t.CandidateStreamKey)] {
			add("relays[%d]: candidate_stream_key reference is not listed in stream_keys", i)
		}
	}
	bindingIDs := make(map[string]bool, len(cfg.Bindings))
	for i, b := range cfg.Bindings {
		kid := backupKeyRefIdentity(b.StreamKey)
		rid := backupRelayRefIdentity(b.Relay)
		if !keyIDs[kid] {
			add("bindings[%d]: stream_key reference is not listed in stream_keys", i)
		}
		if !relayIDs[rid] {
			add("bindings[%d]: relay reference is not listed in relays", i)
		}
		bid := kid + "\x01" + rid
		if bindingIDs[bid] {
			add("bindings[%d]: duplicate binding", i)
		}
		bindingIDs[bid] = true
	}
	for i, t := range cfg.Relays {
		if t.CandidateStreamKey == nil {
			continue
		}
		kid := backupKeyRefIdentity(*t.CandidateStreamKey)
		if !keyIDs[kid] {
			continue // already reported above
		}
		rid := backupRelayIdentity(t.Owner, t.Platform, t.Name)
		if !relayIDs[rid] || !bindingIDs[kid+"\x01"+rid] {
			add("relays[%d]: candidate_stream_key must be bound to this relay (add the binding)", i)
		}
	}
	for i := range cfg.Webhooks {
		w := &cfg.Webhooks[i]
		if msg := validateWebhookName(w.Name); msg != "" {
			add("webhooks[%d]: %s", i, msg)
		}
		if !alert.IsValidKind(w.Kind) {
			add("webhooks[%d]: kind must be one of generic, discord, telegram", i)
		}
		if w.Events == nil {
			add("webhooks[%d]: events is required", i)
		} else {
			normalized, msg := normalizeWebhookEvents(w.Events)
			if msg != "" {
				add("webhooks[%d]: %s", i, msg)
			} else {
				w.Events = normalized
			}
		}
		if w.Kind == alert.KindTelegram {
			if err := alert.ValidateTelegramChatID(w.ChatID); err != nil {
				add("webhooks[%d]: %s", i, err.Error())
			}
		} else if w.ChatID != "" {
			add("webhooks[%d]: chat_id is only valid for telegram webhooks", i)
		}
	}
	return errs
}

const (
	importStatusAdd    = "add"
	importStatusUpdate = "update"
	importStatusSkip   = "skip"
)

type importSection struct {
	Added   int `json:"added"`
	Updated int `json:"updated"`
	Skipped int `json:"skipped"`
}

type configImportResult struct {
	DryRun        bool                      `json:"dry_run"`
	Applied       bool                      `json:"applied"`
	SchemaVersion int                       `json:"schema_version"`
	Summary       importSection             `json:"summary"`
	Sections      map[string]*importSection `json:"sections"`
	Warnings      []string                  `json:"warnings,omitempty"`
}

type importSnapshot struct {
	usersByUsername  map[string]*db.User
	usernameByID     map[int64]string
	keysByIdentity   map[string][]*db.StreamKey
	relaysByIdentity map[string][]*db.RelayTarget
	bindings         map[int64]map[int64]bool
	webhooksByName   map[string][]*db.AlertWebhook
	webhookCount     int
}

func (rt *Router) loadImportSnapshot(ctx context.Context) (*importSnapshot, error) {
	users, err := rt.db.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	keys, err := rt.db.ListStreamKeys(ctx, nil)
	if err != nil {
		return nil, err
	}
	relays, err := rt.db.ListRelayTargets(ctx, nil)
	if err != nil {
		return nil, err
	}
	webhooks, err := rt.db.ListWebhooks(ctx)
	if err != nil {
		return nil, err
	}
	links, err := rt.db.ListRelayBindingStates(ctx)
	if err != nil {
		return nil, err
	}
	snap := &importSnapshot{
		usersByUsername:  make(map[string]*db.User, len(users)),
		usernameByID:     make(map[int64]string, len(users)),
		keysByIdentity:   make(map[string][]*db.StreamKey, len(keys)),
		relaysByIdentity: make(map[string][]*db.RelayTarget, len(relays)),
		bindings:         make(map[int64]map[int64]bool, len(links)),
		webhooksByName:   make(map[string][]*db.AlertWebhook, len(webhooks)),
		webhookCount:     len(webhooks),
	}
	for i := range users {
		u := users[i]
		snap.usersByUsername[u.Username] = &u
		snap.usernameByID[u.ID] = u.Username
	}
	for i := range keys {
		k := keys[i]
		owner := k.Username
		if owner == "" {
			owner = snap.usernameByID[k.UserID]
		}
		id := backupKeyIdentity(owner, k.AppName, k.Title)
		snap.keysByIdentity[id] = append(snap.keysByIdentity[id], &k)
	}
	for i := range relays {
		t := relays[i]
		owner := snap.usernameByID[t.UserID]
		id := backupRelayIdentity(owner, t.Platform, t.Name)
		snap.relaysByIdentity[id] = append(snap.relaysByIdentity[id], &t)
	}
	// snap.bindings maps relay target id -> stream key id -> persistent per-key
	// switch state for every existing binding.
	for relayID, list := range links {
		set := make(map[int64]bool, len(list))
		for _, b := range list {
			set[b.StreamKeyID] = b.IsEnabled
		}
		snap.bindings[relayID] = set
	}
	for i := range webhooks {
		wh := webhooks[i]
		snap.webhooksByName[wh.Name] = append(snap.webhooksByName[wh.Name], &wh)
	}
	return snap, nil
}

type configImportPlan struct {
	cfg    *configExport
	snap   *importSnapshot
	result *configImportResult

	userStatus     []string
	keyStatus      []string
	keyExisting    []*db.StreamKey
	keyAmbiguous   []bool
	relayStatus    []string
	relayExisting  []*db.RelayTarget
	relayAmbiguous []bool
	relayDesired   []bool
	relayRTMPURL   []string
	// relayCandidateIdx holds the cfg.StreamKeys index selected as each relay's
	// candidate key, or -1 when the candidate is unchanged / not imported.
	relayCandidateIdx []int
	webhookStatus     []string
	webhookExisting   []*db.AlertWebhook
	webhookAmbiguous  []bool
	webhookDesired    []bool
	bindingStatus     []string

	newUsernames map[string]bool
	errors       []string
}

func (rt *Router) planConfigImport(ctx context.Context, cfg *configExport, dryRun bool) (*configImportPlan, string) {
	snap, err := rt.loadImportSnapshot(ctx)
	if err != nil {
		return nil, "failed to load current configuration"
	}
	p := &configImportPlan{
		cfg:          cfg,
		snap:         snap,
		newUsernames: make(map[string]bool),
		result: &configImportResult{
			DryRun:        dryRun,
			SchemaVersion: cfg.SchemaVersion,
			Sections: map[string]*importSection{
				"users":       {},
				"stream_keys": {},
				"relays":      {},
				"bindings":    {},
				"webhooks":    {},
			},
		},
	}
	for _, u := range cfg.Users {
		if _, exists := snap.usersByUsername[u.Username]; exists {
			p.userStatus = append(p.userStatus, importStatusSkip)
		} else {
			p.userStatus = append(p.userStatus, importStatusAdd)
			p.newUsernames[u.Username] = true
		}
	}
	keyInputCount := make(map[string]int, len(cfg.StreamKeys))
	for _, k := range cfg.StreamKeys {
		keyInputCount[backupKeyIdentity(k.Owner, k.AppName, k.Title)]++
	}
	relayInputCount := make(map[string]int, len(cfg.Relays))
	for _, t := range cfg.Relays {
		relayInputCount[backupRelayIdentity(t.Owner, t.Platform, t.Name)]++
	}
	webhookInputCount := make(map[string]int, len(cfg.Webhooks))
	for _, w := range cfg.Webhooks {
		webhookInputCount[w.Name]++
	}
	ownerResolve := func(owner string) (int64, bool, bool) {
		if u, ok := snap.usersByUsername[owner]; ok {
			return u.ID, false, true
		}
		if p.newUsernames[owner] {
			return 0, true, true
		}
		return 0, false, false
	}

	keyIdxByIdentity := make(map[string]int, len(cfg.StreamKeys))
	for i, k := range cfg.StreamKeys {
		id := backupKeyIdentity(k.Owner, k.AppName, k.Title)
		keyIdxByIdentity[id] = i
		p.keyExisting = append(p.keyExisting, nil)
		p.keyAmbiguous = append(p.keyAmbiguous, false)
		_, newOwner, ok := ownerResolve(k.Owner)
		if !ok {
			p.errors = append(p.errors, fmt.Sprintf("stream_keys[%d]: owner %q is not defined in users or existing accounts", i, k.Owner))
			p.keyStatus = append(p.keyStatus, importStatusSkip)
			continue
		}
		if keyInputCount[id] > 1 {
			p.keyAmbiguous[i] = true
			p.keyStatus = append(p.keyStatus, importStatusSkip)
			p.warn("stream key %q (%s/%s): duplicate identity in import file, skipped", k.Title, k.Owner, k.AppName)
			continue
		}
		if newOwner {
			p.keyStatus = append(p.keyStatus, importStatusAdd)
			continue
		}
		list := snap.keysByIdentity[id]
		switch len(list) {
		case 0:
			p.keyStatus = append(p.keyStatus, importStatusAdd)
		case 1:
			p.keyExisting[i] = list[0]
			if list[0].IsEnabled != k.IsEnabled || list[0].RecordEnabled != k.RecordEnabled {
				p.keyStatus = append(p.keyStatus, importStatusUpdate)
			} else {
				p.keyStatus = append(p.keyStatus, importStatusSkip)
			}
		default:
			p.keyStatus = append(p.keyStatus, importStatusSkip)
			p.keyAmbiguous[i] = true
			p.warn("stream key %q (%s/%s): multiple existing matches, skipped", k.Title, k.Owner, k.AppName)
		}
	}

	relayIdxByIdentity := make(map[string]int, len(cfg.Relays))
	for i, t := range cfg.Relays {
		id := backupRelayIdentity(t.Owner, t.Platform, t.Name)
		relayIdxByIdentity[id] = i
		p.relayExisting = append(p.relayExisting, nil)
		p.relayAmbiguous = append(p.relayAmbiguous, false)
		p.relayDesired = append(p.relayDesired, false)
		p.relayRTMPURL = append(p.relayRTMPURL, t.RTMPURL)
		p.relayCandidateIdx = append(p.relayCandidateIdx, -1)
		_, newOwner, ok := ownerResolve(t.Owner)
		if !ok {
			p.errors = append(p.errors, fmt.Sprintf("relays[%d]: owner %q is not defined in users or existing accounts", i, t.Owner))
			p.relayStatus = append(p.relayStatus, importStatusSkip)
			continue
		}
		if relayInputCount[id] > 1 {
			p.relayAmbiguous[i] = true
			p.relayStatus = append(p.relayStatus, importStatusSkip)
			p.warn("relay %q (%s/%s): duplicate identity in import file, skipped", t.Name, t.Owner, t.Platform)
			continue
		}
		if newOwner {
			desired := t.IsEnabled && t.IsOneTime
			p.relayDesired[i] = desired
			if t.IsEnabled && !desired {
				p.warn("relay %q imported disabled: stream secret is not exported; re-enter it", t.Name)
			}
			p.relayStatus = append(p.relayStatus, importStatusAdd)
			continue
		}
		list := snap.relaysByIdentity[id]
		switch len(list) {
		case 0:
			desired := t.IsEnabled && t.IsOneTime
			p.relayDesired[i] = desired
			if t.IsEnabled && !desired {
				p.warn("relay %q imported disabled: stream secret is not exported; re-enter it", t.Name)
			}
			p.relayStatus = append(p.relayStatus, importStatusAdd)
		case 1:
			existing := list[0]
			p.relayExisting[i] = existing
			desired := t.IsEnabled && (existing.StreamSecret != "" || t.IsOneTime)
			p.relayDesired[i] = desired
			targetURL := mergeRelayRTMPURL(existing.RTMPURL, t.RTMPURL)
			p.relayRTMPURL[i] = targetURL
			if t.IsEnabled && !desired {
				p.warn("relay %q imported disabled: stream secret is not exported; re-enter it", t.Name)
			}
			if targetURL != existing.RTMPURL && relayURLHasEmbeddedSecrets(existing.RTMPURL) {
				p.warn("relay %q: rtmp_url changed; stored URL userinfo/query values were not exported and were cleared, re-enter them if needed", t.Name)
			}
			if targetURL != existing.RTMPURL || existing.IsEnabled != desired || existing.IsOneTime != t.IsOneTime {
				p.relayStatus = append(p.relayStatus, importStatusUpdate)
			} else {
				p.relayStatus = append(p.relayStatus, importStatusSkip)
			}
		default:
			p.relayStatus = append(p.relayStatus, importStatusSkip)
			p.relayAmbiguous[i] = true
			p.warn("relay %q (%s/%s): multiple existing matches, skipped", t.Name, t.Owner, t.Platform)
		}
	}

	for _, b := range cfg.Bindings {
		kid := backupKeyRefIdentity(b.StreamKey)
		rid := backupRelayRefIdentity(b.Relay)
		ki, kok := keyIdxByIdentity[kid]
		ri, rok := relayIdxByIdentity[rid]
		if !kok || !rok {
			p.bindingStatus = append(p.bindingStatus, importStatusSkip)
			continue
		}
		if p.keyAmbiguous[ki] || p.relayAmbiguous[ri] {
			p.bindingStatus = append(p.bindingStatus, importStatusSkip)
			p.warn("binding %q -> %q skipped: ambiguous existing match", b.StreamKey.Title, b.Relay.Name)
			continue
		}
		if p.keyExisting[ki] != nil && p.relayExisting[ri] != nil {
			existingEnabled, exists := snap.bindings[p.relayExisting[ri].ID][p.keyExisting[ki].ID]
			switch {
			case !exists:
				p.bindingStatus = append(p.bindingStatus, importStatusAdd)
			case b.IsEnabled == nil:
				// Legacy export predating per-key switches carries no intent for
				// this binding: keep the stored switch instead of re-enabling a
				// binding the operator deliberately turned off.
				p.bindingStatus = append(p.bindingStatus, importStatusSkip)
			case existingEnabled != *b.IsEnabled:
				p.bindingStatus = append(p.bindingStatus, importStatusUpdate)
			default:
				p.bindingStatus = append(p.bindingStatus, importStatusSkip)
			}
		} else {
			p.bindingStatus = append(p.bindingStatus, importStatusAdd)
		}
	}

	// Resolve each relay's candidate stream key after bindings are planned so
	// the reference can be checked against the bindings that will exist.
	bindingAdded := make(map[string]bool, len(cfg.Bindings))
	for i, b := range cfg.Bindings {
		if p.bindingStatus[i] == importStatusAdd {
			bindingAdded[backupKeyRefIdentity(b.StreamKey)+"\x01"+backupRelayRefIdentity(b.Relay)] = true
		}
	}
	for i, t := range cfg.Relays {
		if t.CandidateStreamKey == nil {
			continue
		}
		kid := backupKeyRefIdentity(*t.CandidateStreamKey)
		ki, kok := keyIdxByIdentity[kid]
		if !kok || p.keyAmbiguous[ki] {
			p.warn("relay %q: candidate stream key is ambiguous or missing, skipped", t.Name)
			continue
		}
		if p.relayAmbiguous[i] {
			// The relay itself is skipped (duplicate identity or ambiguous
			// existing match); the warning for the relay already covers it.
			continue
		}
		if p.relayStatus[i] == importStatusSkip && p.relayExisting[i] == nil {
			p.warn("relay %q: candidate stream key skipped (relay is not imported)", t.Name)
			continue
		}
		rid := backupRelayIdentity(t.Owner, t.Platform, t.Name)
		existingBinding := false
		if p.relayExisting[i] != nil && p.keyExisting[ki] != nil {
			_, existingBinding = snap.bindings[p.relayExisting[i].ID][p.keyExisting[ki].ID]
		}
		if !existingBinding && !bindingAdded[kid+"\x01"+rid] {
			p.warn("relay %q: candidate stream key is not bound to this relay, skipped", t.Name)
			continue
		}
		if p.relayExisting[i] != nil && p.relayExisting[i].PreferredStreamKeyID != nil &&
			p.keyExisting[ki] != nil && *p.relayExisting[i].PreferredStreamKeyID == p.keyExisting[ki].ID {
			continue // candidate already set to this key
		}
		p.relayCandidateIdx[i] = ki
		if p.relayStatus[i] == importStatusSkip {
			// The only change on this relay is its candidate stream key.
			p.relayStatus[i] = importStatusUpdate
		}
	}

	newWebhooks := 0
	for i, w := range cfg.Webhooks {
		p.webhookExisting = append(p.webhookExisting, nil)
		p.webhookAmbiguous = append(p.webhookAmbiguous, false)
		p.webhookDesired = append(p.webhookDesired, false)
		chatID := ""
		if w.Kind == alert.KindTelegram {
			chatID = w.ChatID
		}
		if webhookInputCount[w.Name] > 1 {
			p.webhookAmbiguous[i] = true
			p.webhookStatus = append(p.webhookStatus, importStatusSkip)
			p.warn("webhook %q: duplicate name in import file, skipped", w.Name)
			continue
		}
		list := snap.webhooksByName[w.Name]
		switch len(list) {
		case 0:
			newWebhooks++
			p.webhookStatus = append(p.webhookStatus, importStatusAdd)
			p.webhookDesired[i] = false
			if w.IsEnabled {
				p.warn("webhook %q imported disabled: URL/token/secret are not exported; re-enter them in the Webhooks page", w.Name)
			}
		case 1:
			existing := list[0]
			p.webhookExisting[i] = existing
			if existing.Kind != w.Kind {
				p.webhookStatus = append(p.webhookStatus, importStatusSkip)
				p.warn("webhook %q skipped: an existing webhook with the same name has kind %q", w.Name, existing.Kind)
				continue
			}
			hasCreds := webhookHasCredentials(existing, chatID)
			desired := w.IsEnabled && hasCreds
			p.webhookDesired[i] = desired
			if w.IsEnabled && !desired {
				p.warn("webhook %q imported disabled: URL/token/secret are not exported; re-enter them in the Webhooks page", w.Name)
			}
			if existing.ChatID != chatID || !equalStrings(existing.Events, w.Events) || existing.IsEnabled != desired {
				p.webhookStatus = append(p.webhookStatus, importStatusUpdate)
			} else {
				p.webhookStatus = append(p.webhookStatus, importStatusSkip)
			}
		default:
			p.webhookStatus = append(p.webhookStatus, importStatusSkip)
			p.webhookAmbiguous[i] = true
			p.warn("webhook %q: multiple existing matches, skipped", w.Name)
		}
	}
	if snap.webhookCount+newWebhooks > maxWebhooks {
		p.errors = append(p.errors, fmt.Sprintf("maximum of %d webhooks would be exceeded", maxWebhooks))
	}

	p.tally("users", p.userStatus)
	p.tally("stream_keys", p.keyStatus)
	p.tally("relays", p.relayStatus)
	p.tally("bindings", p.bindingStatus)
	p.tally("webhooks", p.webhookStatus)
	if len(p.errors) > 0 {
		return nil, strings.Join(p.errors, "; ")
	}
	return p, ""
}

func (p *configImportPlan) warn(format string, args ...any) {
	p.result.Warnings = append(p.result.Warnings, fmt.Sprintf(format, args...))
}

func (p *configImportPlan) tally(section string, statuses []string) {
	sec := p.result.Sections[section]
	for _, st := range statuses {
		switch st {
		case importStatusAdd:
			sec.Added++
			p.result.Summary.Added++
		case importStatusUpdate:
			sec.Updated++
			p.result.Summary.Updated++
		default:
			sec.Skipped++
			p.result.Summary.Skipped++
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func webhookHasCredentials(wh *db.AlertWebhook, chatID string) bool {
	if wh == nil {
		return false
	}
	switch wh.Kind {
	case alert.KindGeneric, alert.KindDiscord:
		return strings.TrimSpace(wh.URL) != ""
	case alert.KindTelegram:
		return strings.TrimSpace(wh.BotToken) != "" && strings.TrimSpace(chatID) != ""
	}
	return false
}

// applyConfigImport writes the planned changes to SQLite. It must be called
// with relayMu, webhookMu and the stream key stripes held so live workers stay
// consistent with the database. SQLite writes are auto-committed one by one, so
// each successful mutation registers a compensating rollback; if any step
// fails, earlier writes are reverted in reverse order and live hub/relay side
// effects are only applied after every database write succeeded.
func (rt *Router) applyConfigImport(ctx context.Context, p *configImportPlan) error {
	cfg := p.cfg
	undo := make([]func(context.Context) error, 0)
	fail := func(err error) error {
		rbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for i := len(undo) - 1; i >= 0; i-- {
			if rerr := undo[i](rbCtx); rerr != nil {
				log.Printf("api: config import rollback step failed: %v", rerr)
			}
		}
		return err
	}
	userIDs := make(map[string]int64, len(p.snap.usernameByID))
	for id, name := range p.snap.usernameByID {
		userIDs[name] = id
	}
	for i, u := range cfg.Users {
		if p.userStatus[i] != importStatusAdd {
			continue
		}
		created, err := rt.db.CreateUserImported(ctx, u.Username, "!", u.Role, u.IsActive)
		if err != nil {
			return fail(fmt.Errorf("create user %q: %w", u.Username, err))
		}
		userID := created.ID
		undo = append(undo, func(rb context.Context) error {
			return rt.db.DeleteUser(rb, userID)
		})
		userIDs[u.Username] = userID
	}

	type keyHotChange struct {
		keyID      int64
		oldEnabled bool
		oldRecord  bool
		newEnabled bool
		newRecord  bool
	}
	hotKeys := make([]keyHotChange, 0)
	keyIDs := make(map[string]int64, len(cfg.StreamKeys))
	for i, sk := range cfg.StreamKeys {
		id := backupKeyIdentity(sk.Owner, sk.AppName, sk.Title)
		switch p.keyStatus[i] {
		case importStatusAdd:
			ownerID, ok := userIDs[sk.Owner]
			if !ok {
				return fail(fmt.Errorf("owner %q not resolved", sk.Owner))
			}
			var created *db.StreamKey
			var err error
			for attempt := 0; attempt < 4; attempt++ {
				gen, gerr := generateStreamKey()
				if gerr != nil {
					return fail(fmt.Errorf("generate stream key: %w", gerr))
				}
				created, err = rt.db.CreateStreamKey(ctx, ownerID, sk.AppName, gen, sk.Title, sk.IsEnabled, sk.RecordEnabled)
				if err == nil || !errors.Is(err, db.ErrConflict) {
					break
				}
			}
			if err != nil {
				return fail(fmt.Errorf("create stream key %q: %w", sk.Title, err))
			}
			keyID := created.ID
			undo = append(undo, func(rb context.Context) error {
				return rt.db.DeleteStreamKey(rb, keyID)
			})
			keyIDs[id] = keyID
		case importStatusUpdate:
			old := *p.keyExisting[i]
			k := old
			k.IsEnabled, k.RecordEnabled = sk.IsEnabled, sk.RecordEnabled
			updated, err := rt.db.UpdateStreamKey(ctx, &k)
			if err != nil {
				return fail(fmt.Errorf("update stream key %q: %w", sk.Title, err))
			}
			prev := old
			undo = append(undo, func(rb context.Context) error {
				_, err := rt.db.UpdateStreamKey(rb, &prev)
				return err
			})
			keyIDs[id] = updated.ID
			hotKeys = append(hotKeys, keyHotChange{
				keyID:      updated.ID,
				oldEnabled: old.IsEnabled,
				oldRecord:  old.RecordEnabled,
				newEnabled: updated.IsEnabled,
				newRecord:  updated.RecordEnabled,
			})
		default:
			if p.keyExisting[i] != nil {
				keyIDs[id] = p.keyExisting[i].ID
			}
		}
	}

	relayIDs := make(map[string]int64, len(cfg.Relays))
	relayObjs := make(map[string]*db.RelayTarget, len(cfg.Relays))
	relayByRowID := make(map[int64]*db.RelayTarget, len(cfg.Relays))
	changedRelayIDs := make([]int64, 0)
	for i, r := range cfg.Relays {
		id := backupRelayIdentity(r.Owner, r.Platform, r.Name)
		switch p.relayStatus[i] {
		case importStatusAdd:
			ownerID, ok := userIDs[r.Owner]
			if !ok {
				return fail(fmt.Errorf("owner %q not resolved", r.Owner))
			}
			created, err := rt.db.CreateRelayTarget(ctx, &db.RelayTarget{
				UserID: ownerID, Platform: r.Platform, Name: r.Name, RTMPURL: r.RTMPURL,
				StreamSecret: "", IsEnabled: p.relayDesired[i], IsOneTime: r.IsOneTime,
			})
			if err != nil {
				return fail(fmt.Errorf("create relay %q: %w", r.Name, err))
			}
			relayID := created.ID
			undo = append(undo, func(rb context.Context) error {
				return rt.db.DeleteRelayTarget(rb, relayID)
			})
			relayIDs[id] = relayID
			relayObjs[id] = created
			relayByRowID[relayID] = created
			changedRelayIDs = append(changedRelayIDs, relayID)
		case importStatusUpdate:
			old := *p.relayExisting[i]
			t := old
			t.RTMPURL, t.IsEnabled, t.IsOneTime = p.relayRTMPURL[i], p.relayDesired[i], r.IsOneTime
			updated, err := rt.db.UpdateRelayTargetConfig(ctx, &t)
			if err != nil {
				return fail(fmt.Errorf("update relay %q: %w", r.Name, err))
			}
			prev := old
			undo = append(undo, func(rb context.Context) error {
				_, err := rt.db.UpdateRelayTargetConfig(rb, &prev)
				return err
			})
			relayIDs[id] = updated.ID
			relayObjs[id] = updated
			relayByRowID[updated.ID] = updated
			changedRelayIDs = append(changedRelayIDs, updated.ID)
		default:
			if p.relayExisting[i] != nil {
				relayIDs[id] = p.relayExisting[i].ID
				relayObjs[id] = p.relayExisting[i]
				relayByRowID[p.relayExisting[i].ID] = p.relayExisting[i]
			}
		}
	}

	boundKeys := make(map[int64]bool)
	for i, b := range cfg.Bindings {
		status := p.bindingStatus[i]
		if status != importStatusAdd && status != importStatusUpdate {
			continue
		}
		keyRef := backupKeyRefIdentity(b.StreamKey)
		relayRef := backupRelayRefIdentity(b.Relay)
		kid, rid := keyIDs[keyRef], relayIDs[relayRef]
		if kid == 0 || rid == 0 {
			return fail(fmt.Errorf("binding references could not be resolved"))
		}
		desired := backupBindingEnabled(b)
		if status == importStatusAdd {
			if err := rt.db.BindRelayToStreamKeyEnabled(ctx, kid, rid, desired); err != nil {
				return fail(fmt.Errorf("bind relay: %w", err))
			}
			boundKeyID, boundRelayID := kid, rid
			undo = append(undo, func(rb context.Context) error {
				return rt.db.UnbindRelayFromStreamKey(rb, boundKeyID, boundRelayID)
			})
			boundKeys[kid] = true
			continue
		}
		// Existing binding whose persistent per-key switch differs: update it
		// and restore the previous value (plus any scheduled plan row removed as
		// redundant and any revertible-default record consumed by the update) on
		// rollback.
		oldEnabled := p.snap.bindings[rid][kid]
		planEnabled, hadPlan, err := rt.db.GetRelayPlanOverride(ctx, kid, rid)
		if err != nil {
			return fail(fmt.Errorf("snapshot relay plan: %w", err))
		}
		undoRec, hadUndo, err := rt.db.GetRelayPlanUndo(ctx, kid, rid)
		if err != nil {
			return fail(fmt.Errorf("snapshot relay plan undo: %w", err))
		}
		if err := rt.db.SetRelayBindingEnabled(ctx, rid, kid, desired); err != nil {
			return fail(fmt.Errorf("update relay binding: %w", err))
		}
		updateRelayID, updateKeyID, restoreEnabled := rid, kid, oldEnabled
		restorePlanEnabled, restoreHadPlan := planEnabled, hadPlan
		restoreUndoRec, restoreHadUndo := undoRec, hadUndo
		undo = append(undo, func(rb context.Context) error {
			if err := rt.db.SetRelayBindingEnabled(rb, updateRelayID, updateKeyID, restoreEnabled); err != nil {
				return err
			}
			if restoreHadPlan {
				if err := rt.db.RestoreRelayPlanOverride(rb, updateKeyID, updateRelayID, restorePlanEnabled); err != nil {
					return err
				}
			}
			if restoreHadUndo {
				return rt.db.RestoreRelayPlanUndo(rb, updateKeyID, updateRelayID, restoreUndoRec)
			}
			return nil
		})
		boundKeys[kid] = true
	}

	for i := range cfg.Relays {
		ki := p.relayCandidateIdx[i]
		if ki < 0 {
			continue
		}
		sk := cfg.StreamKeys[ki]
		kid := keyIDs[backupKeyIdentity(sk.Owner, sk.AppName, sk.Title)]
		r := cfg.Relays[i]
		rid := relayIDs[backupRelayIdentity(r.Owner, r.Platform, r.Name)]
		if kid == 0 || rid == 0 {
			return fail(fmt.Errorf("candidate stream key reference could not be resolved"))
		}
		if _, err := rt.db.SetRelayPreferredStreamKey(ctx, rid, &kid); err != nil {
			return fail(fmt.Errorf("set candidate stream key for relay %q: %w", r.Name, err))
		}
		var prevPref *int64
		if existing := p.relayExisting[i]; existing != nil && existing.PreferredStreamKeyID != nil {
			v := *existing.PreferredStreamKeyID
			prevPref = &v
		}
		restoreRelayID, restorePref := rid, prevPref
		undo = append(undo, func(rb context.Context) error {
			_, err := rt.db.SetRelayPreferredStreamKey(rb, restoreRelayID, restorePref)
			return err
		})
	}

	for i, w := range cfg.Webhooks {
		switch p.webhookStatus[i] {
		case importStatusAdd:
			chatID := ""
			if w.Kind == alert.KindTelegram {
				chatID = w.ChatID
			}
			created, err := rt.db.CreateWebhook(ctx, &db.AlertWebhook{
				Name: w.Name, Kind: w.Kind, ChatID: chatID,
				Events: append([]string(nil), w.Events...), IsEnabled: false,
			})
			if err != nil {
				return fail(fmt.Errorf("create webhook %q: %w", w.Name, err))
			}
			webhookID := created.ID
			undo = append(undo, func(rb context.Context) error {
				return rt.db.DeleteWebhook(rb, webhookID)
			})
		case importStatusUpdate:
			old := *p.webhookExisting[i]
			wh := old
			if wh.Kind == alert.KindTelegram {
				wh.ChatID = w.ChatID
			} else {
				wh.ChatID = ""
			}
			wh.Events = append([]string(nil), w.Events...)
			wh.IsEnabled = p.webhookDesired[i]
			if _, err := rt.db.UpdateWebhook(ctx, &wh); err != nil {
				return fail(fmt.Errorf("update webhook %q: %w", w.Name, err))
			}
			prev := old
			undo = append(undo, func(rb context.Context) error {
				_, err := rt.db.UpdateWebhook(rb, &prev)
				return err
			})
		}
	}

	// Every database write succeeded: now apply live side effects and relay
	// worker synchronization.
	for i, b := range cfg.Bindings {
		if p.bindingStatus[i] != importStatusAdd {
			continue
		}
		kid := keyIDs[backupKeyRefIdentity(b.StreamKey)]
		if t := relayObjs[backupRelayRefIdentity(b.Relay)]; kid != 0 && t != nil {
			rt.trackLiveOneTimeSecret(kid, t)
		}
	}
	for _, hc := range hotKeys {
		if rt.hub != nil && hc.oldEnabled && !hc.newEnabled {
			rt.hub.KickStreamKey(hc.keyID)
		}
		if rt.hub != nil && rt.recorder != nil && hc.oldRecord != hc.newRecord {
			if stream := rt.hub.FindByStreamKeyID(hc.keyID); stream != nil {
				if hc.newRecord {
					rt.recorder.Start(stream)
				} else {
					rt.recorder.Stop(stream)
				}
			}
		}
	}
	affected := make(map[int64]bool, len(boundKeys))
	for id := range boundKeys {
		affected[id] = true
	}
	for _, rid := range changedRelayIDs {
		ids, err := rt.db.ListStreamKeyIDsByRelayTarget(ctx, rid)
		if err != nil {
			return fmt.Errorf("load relay bindings: %w", err)
		}
		for _, kid := range ids {
			affected[kid] = true
			if t := relayByRowID[rid]; t != nil {
				rt.trackLiveOneTimeSecret(kid, t)
			}
		}
	}
	if len(affected) > 0 {
		ids := make([]int64, 0, len(affected))
		for id := range affected {
			ids = append(ids, id)
		}
		rt.syncRelaysForKeys(ids)
	}
	p.result.Applied = true
	return nil
}

// handleImportConfig serves POST /api/v1/config/import. With ?dry_run=true the
// file is validated and diffed against the current database without writing;
// otherwise the plan is applied and recorded in the audit log.
func (rt *Router) handleImportConfig(w http.ResponseWriter, r *http.Request) {
	dryRun := false
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("dry_run"))) {
	case "", "false", "0":
	case "true", "1":
		dryRun = true
	default:
		writeErr(w, http.StatusBadRequest, "dry_run must be true or false")
		return
	}
	if dryRun {
		auditSkip(r)
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(bodyReadTimeout))
	r.Body = http.MaxBytesReader(w, r.Body, configImportMaxBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	var cfg configExport
	if err := dec.Decode(&cfg); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, http.StatusRequestEntityTooLarge, "config file too large (max 1 MiB)")
			return
		}
		writeErr(w, http.StatusBadRequest, "invalid config JSON: "+err.Error())
		return
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "invalid config JSON: unexpected trailing data")
		return
	}
	normalizeBackupConfig(&cfg)
	if errs := rt.validateBackupConfig(&cfg); len(errs) > 0 {
		writeErr(w, http.StatusBadRequest, strings.Join(errs, "; "))
		return
	}
	if !dryRun {
		rt.relayMu.Lock()
		defer rt.relayMu.Unlock()
		rt.webhookMu.Lock()
		defer rt.webhookMu.Unlock()
		keys, err := rt.db.ListStreamKeys(r.Context(), nil)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "failed to load stream keys")
			return
		}
		ids := make([]int64, 0, len(keys))
		for _, k := range keys {
			ids = append(ids, k.ID)
		}
		unlock := rt.lockStreamKeys(ids)
		defer unlock()
	}
	plan, msg := rt.planConfigImport(r.Context(), &cfg, dryRun)
	if msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	if dryRun {
		writeJSON(w, http.StatusOK, plan.result)
		return
	}
	if err := rt.applyConfigImport(r.Context(), plan); err != nil {
		log.Printf("api: config import failed: %v", err)
		writeErr(w, http.StatusInternalServerError, "config import failed")
		return
	}
	auditSetTargetRef(r, "config", "config import")
	auditSetDetail(r, map[string]any{
		"added":   plan.result.Summary.Added,
		"updated": plan.result.Summary.Updated,
		"skipped": plan.result.Summary.Skipped,
	})
	writeJSON(w, http.StatusOK, plan.result)
}
