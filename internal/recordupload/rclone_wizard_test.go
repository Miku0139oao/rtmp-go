package recordupload

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func stubObscure(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	return "stub-obscured", nil
}

func TestBuildRemoteProviders(t *testing.T) {
	// Google Drive: token compacted, optional client pair, scope fixed.
	b, err := BuildRemote(RemoteSpec{
		Provider: "gdrive", RemoteName: "gdrive", Path: "/rtmp/",
		Options: map[string]string{"token": "{\n  \"access_token\": \"a\",\n  \"refresh_token\": \"r\"\n}", "client_id": "  ", "client_secret": ""},
	}, stubObscure)
	if err != nil {
		t.Fatalf("gdrive: %v", err)
	}
	if b.Remote != "gdrive:rtmp" || !b.NeedsConfig {
		t.Fatalf("gdrive built = %+v", b)
	}
	for _, want := range []string{"[gdrive]\n", "type = drive\n", "scope = drive.file\n", `token = {"access_token":"a","refresh_token":"r"}`} {
		if !strings.Contains(b.Section, want) {
			t.Fatalf("gdrive section missing %q:\n%s", want, b.Section)
		}
	}
	if strings.Contains(b.Section, "\n  ") {
		t.Fatalf("token not compacted:\n%s", b.Section)
	}

	// S3: defaults for region, fixed provider/env_auth lines, bucket path required.
	b, err = BuildRemote(RemoteSpec{Provider: "s3", RemoteName: "s3", Path: " my-bucket/recs ", Options: map[string]string{"access_key_id": "AK", "secret_access_key": "SK"}}, stubObscure)
	if err != nil {
		t.Fatalf("s3: %v", err)
	}
	if b.Remote != "s3:my-bucket/recs" || !strings.Contains(b.Section, "provider = AWS\n") || !strings.Contains(b.Section, "region = us-east-1\n") || !strings.Contains(b.Section, "access_key_id = AK\n") {
		t.Fatalf("s3 built = %+v section=\n%s", b, b.Section)
	}

	// R2: endpoint validated, no region line needed (rclone Cloudflare default).
	b, err = BuildRemote(RemoteSpec{Provider: "r2", RemoteName: "r2", Path: "bucket", Options: map[string]string{"access_key_id": "AK", "secret_access_key": "SK", "endpoint": "https://acc.r2.cloudflarestorage.com"}}, stubObscure)
	if err != nil {
		t.Fatalf("r2: %v", err)
	}
	if !strings.Contains(b.Section, "provider = Cloudflare\n") || !strings.Contains(b.Section, "endpoint = https://acc.r2.cloudflarestorage.com\n") {
		t.Fatalf("r2 section=\n%s", b.Section)
	}

	// S3-compatible with path style.
	b, err = BuildRemote(RemoteSpec{Provider: "s3compat", RemoteName: "minio", Path: "recs", Options: map[string]string{"access_key_id": "AK", "secret_access_key": "SK", "endpoint": "http://minio.local:9000", "force_path_style": "true", "region": ""}}, stubObscure)
	if err != nil {
		t.Fatalf("s3compat: %v", err)
	}
	if !strings.Contains(b.Section, "provider = Other\n") || !strings.Contains(b.Section, "force_path_style = true\n") || !strings.Contains(b.Section, "region = us-east-1\n") {
		t.Fatalf("s3compat section=\n%s", b.Section)
	}
	// An explicit false must be emitted (rclone's default is true).
	b, err = BuildRemote(RemoteSpec{Provider: "s3compat", RemoteName: "minio", Path: "recs", Options: map[string]string{"access_key_id": "AK", "secret_access_key": "SK", "endpoint": "https://minio.example", "force_path_style": "false"}}, stubObscure)
	if err != nil {
		t.Fatalf("s3compat false: %v", err)
	}
	if !strings.Contains(b.Section, "force_path_style = false\n") {
		t.Fatalf("explicit false dropped:\n%s", b.Section)
	}
	// Omitted stays omitted (rclone default applies).
	b, err = BuildRemote(RemoteSpec{Provider: "s3compat", RemoteName: "minio", Path: "recs", Options: map[string]string{"access_key_id": "AK", "secret_access_key": "SK", "endpoint": "https://minio.example"}}, stubObscure)
	if err != nil {
		t.Fatalf("s3compat omitted: %v", err)
	}
	if strings.Contains(b.Section, "force_path_style") {
		t.Fatalf("omitted force_path_style emitted:\n%s", b.Section)
	}

	// WebDAV password is obscured (never stored in plaintext).
	b, err = BuildRemote(RemoteSpec{Provider: "webdav", RemoteName: "nextcloud", Path: "Recordings", Options: map[string]string{"url": "https://cloud.example/remote.php/dav/files/me/", "vendor": "Nextcloud", "user": "me", "pass": "hunter2"}}, stubObscure)
	if err != nil {
		t.Fatalf("webdav: %v", err)
	}
	if strings.Contains(b.Section, "hunter2") {
		t.Fatalf("webdav password stored in plaintext:\n%s", b.Section)
	}
	if !strings.Contains(b.Section, "vendor = nextcloud\n") || !strings.Contains(b.Section, "pass = stub-obscured\n") {
		t.Fatalf("webdav section=\n%s", b.Section)
	}
	if b.Remote != "nextcloud:Recordings" {
		t.Fatalf("webdav remote = %q", b.Remote)
	}

	// OneDrive / Dropbox.
	for _, prov := range []string{"onedrive", "dropbox"} {
		opts := map[string]string{"token": `{"access_token":"x"}`}
		if prov == "onedrive" {
			opts["drive_type"] = "business"
		}
		b, err = BuildRemote(RemoteSpec{Provider: prov, RemoteName: prov, Options: opts}, stubObscure)
		if err != nil {
			t.Fatalf("%s: %v", prov, err)
		}
		if b.Remote != prov+":" || !strings.Contains(b.Section, "type = "+prov+"\n") {
			t.Fatalf("%s built = %+v", prov, b)
		}
	}
	if _, err := BuildRemote(RemoteSpec{Provider: "dropbox", RemoteName: "dropbox", Options: map[string]string{"token": `{"access_token":"x"}`, "drive_type": "business"}}, stubObscure); err == nil {
		t.Fatal("dropbox accepted drive_type")
	}

	// Local provider: absolute directory, no config section.
	b, err = BuildRemote(RemoteSpec{Provider: "local", Path: filepath.Join(t.TempDir(), "cloud-out")}, stubObscure)
	if err != nil {
		t.Fatalf("local: %v", err)
	}
	if b.NeedsConfig || b.Section != "" || b.Remote == "" {
		t.Fatalf("local built = %+v", b)
	}

	// Error cases.
	cases := []struct {
		spec RemoteSpec
		want string
	}{
		{RemoteSpec{Provider: "nope", RemoteName: "x", Path: "y"}, "unsupported provider"},
		{RemoteSpec{Provider: "gdrive", RemoteName: "gdrive", Options: map[string]string{}}, "token is required"},
		{RemoteSpec{Provider: "gdrive", RemoteName: "gdrive", Options: map[string]string{"token": "not json"}}, "JSON token"},
		{RemoteSpec{Provider: "gdrive", RemoteName: "gdrive", Options: map[string]string{"token": `{"a":1}`, "client_id": "only"}}, "provided together"},
		{RemoteSpec{Provider: "gdrive", RemoteName: "bad,name", Options: map[string]string{"token": `{"a":1}`}}, "remote_name"},
		{RemoteSpec{Provider: "gdrive", RemoteName: "", Options: map[string]string{"token": `{"a":1}`}}, "remote_name"},
		{RemoteSpec{Provider: "gdrive", RemoteName: "gdrive", Options: map[string]string{"token": `{"a":1}`, "type": "local"}}, "unknown option"},
		{RemoteSpec{Provider: "gdrive", RemoteName: "gdrive", Path: "../x", Options: map[string]string{"token": `{"a":1}`}}, "path"},
		{RemoteSpec{Provider: "s3", RemoteName: "s3", Path: "bucket", Options: map[string]string{"access_key_id": "AK"}}, "secret_access_key is required"},
		{RemoteSpec{Provider: "s3", RemoteName: "s3", Path: "bucket", Options: map[string]string{"access_key_id": "AK", "secret_access_key": "SK", "region": "us\n-east-1"}}, "control characters"},
		{RemoteSpec{Provider: "s3", RemoteName: "s3", Options: map[string]string{"access_key_id": "AK", "secret_access_key": "SK"}}, "path is required"},
		{RemoteSpec{Provider: "s3", RemoteName: "s3", Path: "/", Options: map[string]string{"access_key_id": "AK", "secret_access_key": "SK"}}, "path is required"},
		{RemoteSpec{Provider: "r2", RemoteName: "r2", Path: "///", Options: map[string]string{"access_key_id": "AK", "secret_access_key": "SK", "endpoint": "https://a.r2.cloudflarestorage.com"}}, "path is required"},
		{RemoteSpec{Provider: "s3compat", RemoteName: "s3c", Path: "b", Options: map[string]string{"access_key_id": "AK", "secret_access_key": "SK", "endpoint": "ftp://host"}}, "http(s) URL"},
		{RemoteSpec{Provider: "s3compat", RemoteName: "s3c", Path: "b", Options: map[string]string{"access_key_id": "AK", "secret_access_key": "SK", "endpoint": "https://h", "force_path_style": "yes"}}, "true or false"},
		{RemoteSpec{Provider: "webdav", RemoteName: "w", Options: map[string]string{"url": "https://h", "user": "u", "pass": "p", "vendor": "bad"}}, "vendor must be one of"},
		{RemoteSpec{Provider: "local", Path: "relative/dir"}, "absolute"},
		{RemoteSpec{Provider: "local", Path: "/abs/dir", Options: map[string]string{"x": "y"}}, "not supported"},
	}
	for i, tc := range cases {
		if _, err := BuildRemote(tc.spec, stubObscure); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("case %d: err = %v, want substring %q", i, err, tc.want)
		}
	}
}

func TestObscureWithRclone(t *testing.T) {
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone binary not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	enc, err := ObscureWithRclone(ctx, bin, "hunter2")
	if err != nil {
		t.Fatalf("ObscureWithRclone: %v", err)
	}
	if enc == "" || strings.Contains(enc, "hunter2") {
		t.Fatalf("obscured value = %q", enc)
	}
	// rclone reveal must recover the original password.
	rev, err := exec.Command(bin, "reveal", enc).Output()
	if err != nil || strings.TrimSpace(string(rev)) != "hunter2" {
		t.Fatalf("rclone reveal = %q err=%v", rev, err)
	}
	// BuildRemote with the real obscurer never stores the plaintext.
	built, err := BuildRemote(RemoteSpec{Provider: "webdav", RemoteName: "nextcloud", Options: map[string]string{
		"url": "https://cloud.example/dav", "user": "me", "pass": "hunter2",
	}}, func(p string) (string, error) { return ObscureWithRclone(ctx, bin, p) })
	if err != nil {
		t.Fatalf("BuildRemote webdav: %v", err)
	}
	if strings.Contains(built.Section, "hunter2") {
		t.Fatalf("webdav section leaked plaintext password:\n%s", built.Section)
	}
	var passLine string
	for _, line := range strings.Split(built.Section, "\n") {
		if strings.HasPrefix(line, "pass = ") {
			passLine = strings.TrimPrefix(line, "pass = ")
		}
	}
	if passLine == "" {
		t.Fatalf("webdav section missing pass:\n%s", built.Section)
	}
	rev2, err := exec.Command(bin, "reveal", passLine).Output()
	if err != nil || strings.TrimSpace(string(rev2)) != "hunter2" {
		t.Fatalf("reveal of section password = %q err=%v", rev2, err)
	}
}

func TestMergeRcloneSection(t *testing.T) {
	section := "[gdrive]\ntype = drive\ntoken = {\"a\":1}\n"
	// Empty existing content.
	got, err := MergeRcloneSection("", "gdrive", section)
	if err != nil || got != section {
		t.Fatalf("empty merge = %q err=%v", got, err)
	}
	// Append preserving other sections and comments.
	existing := "# my config\n[s3]\ntype = s3\n\n[other]\ntype = local\n"
	got, err = MergeRcloneSection(existing, "gdrive", section)
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	want := "# my config\n[s3]\ntype = s3\n\n[other]\ntype = local\n\n[gdrive]\ntype = drive\ntoken = {\"a\":1}\n"
	if got != want {
		t.Fatalf("append result:\n%q\nwant:\n%q", got, want)
	}
	// Replace an existing middle section, preserving neighbours.
	existing = "[a]\ntype = local\n\n[b]\ntype = drive\ntoken = old\n\n[c]\ntype = s3\n"
	got, err = MergeRcloneSection(existing, "b", "[b]\ntype = drive\ntoken = {\"new\":1}\n")
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	want = "[a]\ntype = local\n\n[b]\ntype = drive\ntoken = {\"new\":1}\n\n[c]\ntype = s3\n"
	if got != want {
		t.Fatalf("replace result:\n%q\nwant:\n%q", got, want)
	}
	// Replace last section / CRLF input.
	existing = "[a]\r\ntype = local\r\n\r\n[b]\r\ntype = old\r\n"
	got, err = MergeRcloneSection(existing, "b", "[b]\ntype = new\n")
	if err != nil || got != "[a]\ntype = local\n\n[b]\ntype = new\n" {
		t.Fatalf("replace last = %q err=%v", got, err)
	}
	// Section names are case-sensitive like rclone: configuring "foo" must not
	// touch an unrelated "[Foo]" section (it is appended as a new remote).
	existing = "[Foo]\ntype = drive\ntoken = {\"keep\":1}\n"
	got, err = MergeRcloneSection(existing, "foo", "[foo]\ntype = local\n")
	if err != nil {
		t.Fatalf("case sensitivity: %v", err)
	}
	if !strings.Contains(got, "[Foo]\ntype = drive\ntoken = {\"keep\":1}\n") || !strings.Contains(got, "[foo]\ntype = local\n") {
		t.Fatalf("case-variant section overwritten:\n%s", got)
	}
	// Invalid names rejected.
	for _, n := range []string{"", "a[b]", "a\nb"} {
		if _, err := MergeRcloneSection(existing, n, section); err == nil {
			t.Errorf("MergeRcloneSection accepted name %q", n)
		}
	}
	// Comments trailing a replaced section / belonging to the next section
	// are preserved.
	existing = "[a]\ntype = local\n\n[b]\ntype = old\n\n# next section comment\n[c]\ntype = s3\n"
	got, err = MergeRcloneSection(existing, "b", "[b]\ntype = new\n")
	if err != nil {
		t.Fatalf("comments replace: %v", err)
	}
	want = "[a]\ntype = local\n\n[b]\ntype = new\n\n# next section comment\n[c]\ntype = s3\n"
	if got != want {
		t.Fatalf("comments replace result:\n%q\nwant:\n%q", got, want)
	}
	// Trailing comment after the replaced last section is preserved.
	existing = "[a]\ntype = local\n\n[b]\ntype = old\n# trailing note\n"
	got, err = MergeRcloneSection(existing, "b", "[b]\ntype = new\n")
	if err != nil || strings.Contains(got, "type = old") || !strings.Contains(got, "# trailing note\n") || !strings.Contains(got, "[b]\ntype = new\n") {
		t.Fatalf("trailing comment preserve = %q err=%v", got, err)
	}
	// UTF-8 BOM is kept and a BOM-prefixed header is still matched for append.
	got, err = MergeRcloneSection("\ufeff[a]\ntype = local\n", "b", "[b]\ntype = new\n")
	if err != nil || !strings.HasPrefix(got, "\ufeff[a]\n") || !strings.Contains(got, "\n\n[b]\ntype = new\n") {
		t.Fatalf("BOM append = %q err=%v", got, err)
	}
	// Duplicate sections with the same name are collapsed to one.
	existing = "[a]\ntype = local\n\n[b]\ntype = old1\n\n[b]\ntype = old2\n\n[c]\ntype = s3\n"
	got, err = MergeRcloneSection(existing, "b", "[b]\ntype = new\n")
	if err != nil {
		t.Fatalf("duplicate replace: %v", err)
	}
	if strings.Count(got, "[b]") != 1 || strings.Contains(got, "old1") || strings.Contains(got, "old2") || !strings.Contains(got, "[c]\ntype = s3\n") || !strings.Contains(got, "[a]\ntype = local\n") {
		t.Fatalf("duplicate collapse result:\n%s", got)
	}
}

func TestTestWizardRemoteLocalRealRclone(t *testing.T) {
	bin, err := exec.LookPath("rclone")
	if err != nil {
		t.Skip("rclone binary not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dest := filepath.Join(t.TempDir(), "wizard-out")
	built, err := BuildRemote(RemoteSpec{Provider: "local", Path: dest}, stubObscure)
	if err != nil {
		t.Fatalf("BuildRemote local: %v", err)
	}
	if msg, err := TestWizardRemote(ctx, built, bin, ""); err != nil || msg == "" {
		t.Fatalf("TestWizardRemote local = %q err=%v", msg, err)
	}
	if st, err := os.Stat(dest); err != nil || !st.IsDir() {
		t.Fatalf("destination not created: %v", err)
	}
	// Invalid destination type for a config-based provider: error must not
	// leak the temporary config path.
	bad, err := BuildRemote(RemoteSpec{Provider: "s3compat", RemoteName: "s3c", Path: "bucket", Options: map[string]string{
		"access_key_id": "AK", "secret_access_key": "S3CRET", "endpoint": "http://127.0.0.1:1",
	}}, stubObscure)
	if err != nil {
		t.Fatalf("BuildRemote s3compat: %v", err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel2()
	_, err = TestWizardRemote(ctx2, bad, bin, "")
	if err == nil {
		t.Fatal("unreachable endpoint succeeded")
	}
	if strings.Contains(err.Error(), "rtmp-rclone-wizard") || strings.Contains(err.Error(), "S3CRET") {
		t.Fatalf("error leaked secret/temp path: %v", err)
	}
}
