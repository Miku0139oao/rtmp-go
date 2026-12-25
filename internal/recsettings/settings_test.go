package recsettings

import (
	"path/filepath"
	"strings"
	"testing"
)

func intp(v int) *int       { return &v }
func boolp(v bool) *bool    { return &v }
func strp(v string) *string { return &v }

func TestEffectiveDefaultsAndOverrides(t *testing.T) {
	base := Defaults{Settings: Settings{
		Enabled: false, MaxSizeMB: 0, MaxTotalGB: 10, RetentionDays: 0,
		SegmentMinutes: 0, SegmentSizeMB: 0,
		CloudEnabled: false, CloudRemote: "", RcloneBin: "rclone", RcloneConfig: "",
		KeepLocal: false, Concurrency: 1, MaxAttempts: 5, BWLimit: "",
	}}
	// Empty overrides keep env defaults.
	got := Effective(base, Overrides{})
	if got != base.Settings {
		t.Fatalf("empty overrides = %+v", got)
	}
	// Enabling cloud with no segment limits applies the 10m/512MiB defaults.
	ov := Overrides{Enabled: boolp(true), CloudEnabled: boolp(true), CloudRemote: strp(" gdrive:recs ")}
	got = Effective(base, ov)
	if !got.Enabled || !got.CloudEnabled || got.CloudRemote != "gdrive:recs" {
		t.Fatalf("effective = %+v", got)
	}
	if got.SegmentMinutes != 10 || got.SegmentSizeMB != 512 {
		t.Fatalf("cloud default segments = %dm/%dMiB, want 10/512", got.SegmentMinutes, got.SegmentSizeMB)
	}
	// An explicit override 0 disables the automatic cloud rotation.
	got = Effective(base, Overrides{Enabled: boolp(true), CloudEnabled: boolp(true), CloudRemote: strp("gdrive:recs"), SegmentMinutes: intp(0)})
	if got.SegmentMinutes != 0 || got.SegmentSizeMB != 0 {
		t.Fatalf("explicit segment override = %dm/%dMiB, want 0/0", got.SegmentMinutes, got.SegmentSizeMB)
	}
	// An explicit env segment value also disables the paired defaults.
	envSet := base
	envSet.SegmentSizeMB = 64
	envSet.SegmentSizeSet = true
	got = Effective(envSet, Overrides{Enabled: boolp(true), CloudEnabled: boolp(true), CloudRemote: strp("gdrive:recs")})
	if got.SegmentMinutes != 0 || got.SegmentSizeMB != 64 {
		t.Fatalf("env segment = %dm/%dMiB, want 0/64", got.SegmentMinutes, got.SegmentSizeMB)
	}
	// Turning cloud off via override drops the baked env cloud rotation too.
	envCloud := Defaults{Settings: base.Settings, SegmentMinutesSet: false, SegmentSizeSet: false}
	envCloud.CloudEnabled = true
	envCloud.CloudRemote = "gdrive:recs"
	got = Effective(envCloud, Overrides{CloudEnabled: boolp(false)})
	if got.CloudEnabled || got.SegmentMinutes != 0 || got.SegmentSizeMB != 0 {
		t.Fatalf("cloud disabled override = %+v", got)
	}
	// Empty rclone_bin falls back to "rclone".
	got = Effective(base, Overrides{RcloneBin: strp("   ")})
	if got.RcloneBin != "rclone" {
		t.Fatalf("rclone_bin = %q, want rclone", got.RcloneBin)
	}
}

func TestValidateSettings(t *testing.T) {
	valid := Settings{MaxTotalGB: 10, Concurrency: 1, MaxAttempts: 5, RcloneBin: "rclone"}
	if err := Validate(valid); err != nil {
		t.Fatalf("valid settings rejected: %v", err)
	}
	bad := []Settings{
		{Concurrency: 0, MaxAttempts: 5},
		{Concurrency: 9, MaxAttempts: 5},
		{Concurrency: 1, MaxAttempts: 0},
		{Concurrency: 1, MaxAttempts: 101},
		{Concurrency: 1, MaxAttempts: 5, MaxSizeMB: -1},
		{Concurrency: 1, MaxAttempts: 5, MaxTotalGB: 1025},
		{Concurrency: 1, MaxAttempts: 5, RetentionDays: -1},
		{Concurrency: 1, MaxAttempts: 5, SegmentMinutes: 1441},
		{Concurrency: 1, MaxAttempts: 5, SegmentSizeMB: 1<<20 + 1},
		{Concurrency: 1, MaxAttempts: 5, RcloneBin: "-rclone"},
		{Concurrency: 1, MaxAttempts: 5, RcloneBin: "rclone\nx"},
		{Concurrency: 1, MaxAttempts: 5, BWLimit: "-1M"},
		{Concurrency: 1, MaxAttempts: 5, CloudEnabled: true, CloudRemote: "gdrive:recs"}, // enabled false
		{Enabled: true, Concurrency: 1, MaxAttempts: 5, CloudEnabled: true, CloudRemote: ""},
		{Enabled: true, Concurrency: 1, MaxAttempts: 5, CloudEnabled: true, CloudRemote: "gdrive:../x"},
		{Concurrency: 1, MaxAttempts: 5, CloudRemote: "bad,param:1:x"},
	}
	for i, s := range bad {
		if err := Validate(s); err == nil {
			t.Errorf("bad[%d] accepted: %+v", i, s)
		}
	}
	err := Validate(Settings{Concurrency: 1, MaxAttempts: 5, CloudEnabled: true})
	if err == nil || !strings.Contains(err.Error(), "requires recording") {
		t.Fatalf("cloud without recording error = %v", err)
	}
}

func TestOverridesFields(t *testing.T) {
	ov := Overrides{Enabled: boolp(true), CloudRemote: strp("x:y"), MaxAttempts: intp(2)}
	fields := ov.Fields()
	want := []string{"cloud_remote", "enabled", "max_attempts"}
	if strings.Join(fields, ",") != strings.Join(want, ",") {
		t.Fatalf("fields = %v, want %v", fields, want)
	}
	if !(Overrides{}).IsEmpty() || ov.IsEmpty() {
		t.Fatalf("IsEmpty broken")
	}
}

func TestResolveClampsAndFallsBackSafely(t *testing.T) {
	base := Settings{Enabled: false, MaxTotalGB: 10, Concurrency: 1, MaxAttempts: 5, RcloneBin: "rclone"}
	// Env cloud enabled while recording disabled: inert cloud, no segment defaults.
	d := Defaults{Settings: base}
	d.CloudEnabled = true
	d.CloudRemote = "gdrive:recs"
	s, adj := Resolve(d, Overrides{})
	if !adj || s.CloudEnabled || s.Enabled || s.SegmentMinutes != 0 || s.SegmentSizeMB != 0 {
		t.Fatalf("cloud-only env resolve = %+v adj=%v", s, adj)
	}
	// Stored override enabled=false must not fail open when env enabled cloud.
	d2 := Defaults{Settings: base}
	d2.Enabled = true
	d2.CloudEnabled = true
	d2.CloudRemote = "gdrive:recs"
	s, adj = Resolve(d2, Overrides{Enabled: boolp(false)})
	if !adj || s.Enabled || s.CloudEnabled {
		t.Fatalf("override disable resolve = %+v adj=%v", s, adj)
	}
	// Invalid stored override value falls back to env defaults, not fail-open.
	s, adj = Resolve(d2, Overrides{MaxTotalGB: intp(-5), Enabled: boolp(false)})
	if !adj || !s.Enabled || !s.CloudEnabled || s.CloudRemote != "gdrive:recs" || s.MaxTotalGB != 10 {
		t.Fatalf("invalid override fallback = %+v adj=%v", s, adj)
	}
	// Invalid environment cloud remote is sanitized; local recording survives.
	d3 := Defaults{Settings: base}
	d3.Enabled = true
	d3.CloudEnabled = true
	d3.CloudRemote = "-bad:remote"
	s, adj = Resolve(d3, Overrides{})
	if !adj || !s.Enabled || s.CloudEnabled || s.CloudRemote != "" || s.RcloneBin != "rclone" {
		t.Fatalf("invalid env remote resolve = %+v adj=%v", s, adj)
	}
	// Valid override enabling recording + cloud keeps cloud and applies segments.
	ov := Overrides{Enabled: boolp(true), CloudEnabled: boolp(true), CloudRemote: strp("gdrive:recs")}
	s, adj = Resolve(d, ov)
	if adj || !s.Enabled || !s.CloudEnabled || s.CloudRemote != "gdrive:recs" || s.SegmentMinutes != 10 || s.SegmentSizeMB != 512 {
		t.Fatalf("valid enable resolve = %+v adj=%v", s, adj)
	}
}

func TestValidateRcloneConfigPathAndNormalizedOverrides(t *testing.T) {
	tmp := t.TempDir()
	good := []string{"", filepath.Join(tmp, "rclone.conf"), filepath.Join(tmp, "nested", "other.conf")}
	for _, p := range good {
		s := Settings{MaxTotalGB: 10, Concurrency: 1, MaxAttempts: 5, RcloneBin: "rclone", RcloneConfig: p}
		if err := Validate(s); err != nil {
			t.Errorf("Validate rclone_config %q = %v, want nil", p, err)
		}
	}
	bad := []string{
		"relative/rclone.conf",
		filepath.Join(tmp, "rclone.txt"),
		tmp + string(filepath.Separator) + "sub" + string(filepath.Separator) + ".." + string(filepath.Separator) + "x.conf",
		"-" + string(filepath.Separator) + "x.conf",
		filepath.Join(tmp, "bad\n.conf"),
	}
	for _, p := range bad {
		s := Settings{MaxTotalGB: 10, Concurrency: 1, MaxAttempts: 5, RcloneBin: "rclone", RcloneConfig: p}
		if err := Validate(s); err == nil {
			t.Errorf("Validate rclone_config %q = nil, want error", p)
		}
	}
	ov := Overrides{
		CloudRemote:  strp("  gdrive:recs  "),
		RcloneBin:    strp("  rclone "),
		RcloneConfig: strp(" /etc/rclone/./rclone.conf "),
		BWLimit:      strp(" 10M "),
		MaxAttempts:  intp(3),
	}
	n := ov.Normalized()
	if *n.CloudRemote != "gdrive:recs" || *n.RcloneBin != "rclone" || *n.BWLimit != "10M" || *n.MaxAttempts != 3 {
		t.Fatalf("normalized = %+v", n)
	}
	if filepath.Base(*n.RcloneConfig) != "rclone.conf" || strings.Contains(*n.RcloneConfig, "/./") {
		t.Fatalf("normalized rclone_config = %q", *n.RcloneConfig)
	}
	if *ov.CloudRemote != "  gdrive:recs  " {
		t.Fatal("Normalized mutated receiver")
	}
}
