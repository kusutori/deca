package paths

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathsUnixXDGAndDefaults(t *testing.T) {
	origGOOS := runtimeGOOS
	origGetenv := getenvFunc
	defer func() {
		runtimeGOOS = origGOOS
		getenvFunc = origGetenv
	}()

	runtimeGOOS = "linux"
	env := map[string]string{
		"HOME": "/home/tester",
	}
	getenvFunc = func(k string) string { return env[k] }

	if got, want := ConfigDir(), filepath.Join("/home/tester", ".config", "deca"); got != want {
		t.Fatalf("ConfigDir() = %q, want %q", got, want)
	}
	if got, want := StateDir(), filepath.Join("/home/tester", ".local", "state", "deca"); got != want {
		t.Fatalf("StateDir() = %q, want %q", got, want)
	}
	if got, want := DataDir(), filepath.Join("/home/tester", ".local", "share", "deca"); got != want {
		t.Fatalf("DataDir() = %q, want %q", got, want)
	}
	if got, want := PackagesDir(), filepath.Join("/home/tester", ".local", "share", "deca", "packages"); got != want {
		t.Fatalf("PackagesDir() = %q, want %q", got, want)
	}
	if got, want := CacheDir(), filepath.Join("/home/tester", ".cache", "deca"); got != want {
		t.Fatalf("CacheDir() = %q, want %q", got, want)
	}
	if got, want := BinDir(), filepath.Join("/home/tester", ".local", "bin"); got != want {
		t.Fatalf("BinDir() = %q, want %q", got, want)
	}
	if got, want := DesktopDir(), filepath.Join("/home/tester", ".local", "share", "applications"); got != want {
		t.Fatalf("DesktopDir() = %q, want %q", got, want)
	}

	// XDG overrides
	env["XDG_CONFIG_HOME"] = "/xdg/cfg"
	env["XDG_STATE_HOME"] = "/xdg/state"
	env["XDG_DATA_HOME"] = "/xdg/data"
	env["XDG_CACHE_HOME"] = "/xdg/cache"

	if got, want := ConfigDir(), filepath.Join("/xdg/cfg", "deca"); got != want {
		t.Fatalf("XDG ConfigDir() = %q, want %q", got, want)
	}
	if got, want := StateDir(), filepath.Join("/xdg/state", "deca"); got != want {
		t.Fatalf("XDG StateDir() = %q, want %q", got, want)
	}
	if got, want := DataDir(), filepath.Join("/xdg/data", "deca"); got != want {
		t.Fatalf("XDG DataDir() = %q, want %q", got, want)
	}
	if got, want := CacheDir(), filepath.Join("/xdg/cache", "deca"); got != want {
		t.Fatalf("XDG CacheDir() = %q, want %q", got, want)
	}
	if got, want := DesktopDir(), filepath.Join("/xdg/data", "applications"); got != want {
		t.Fatalf("XDG DesktopDir() = %q, want %q", got, want)
	}
}

func TestPathsWindows(t *testing.T) {
	origGOOS := runtimeGOOS
	origGetenv := getenvFunc
	defer func() {
		runtimeGOOS = origGOOS
		getenvFunc = origGetenv
	}()

	runtimeGOOS = "windows"
	env := map[string]string{
		"USERPROFILE":  "/users/win",
		"APPDATA":      "/users/win/AppData/Roaming",
		"LOCALAPPDATA": "/users/win/AppData/Local",
	}
	getenvFunc = func(k string) string { return env[k] }

	if got, want := ConfigDir(), filepath.Join("/users/win/AppData/Roaming", "deca"); got != want {
		t.Fatalf("Windows ConfigDir() = %q, want %q", got, want)
	}
	if got, want := StateDir(), filepath.Join("/users/win/AppData/Local", "deca"); got != want {
		t.Fatalf("Windows StateDir() = %q, want %q", got, want)
	}
	if got, want := DataDir(), filepath.Join("/users/win/AppData/Local", "deca"); got != want {
		t.Fatalf("Windows DataDir() = %q, want %q", got, want)
	}
	if got, want := CacheDir(), filepath.Join("/users/win/AppData/Local", "deca", "cache"); got != want {
		t.Fatalf("Windows CacheDir() = %q, want %q", got, want)
	}
	if got, want := BinDir(), filepath.Join("/users/win/AppData/Local", "deca", "bin"); got != want {
		t.Fatalf("Windows BinDir() = %q, want %q", got, want)
	}

	// Fallbacks when APPDATA/LOCALAPPDATA unset
	delete(env, "APPDATA")
	delete(env, "LOCALAPPDATA")
	if got, want := ConfigDir(), filepath.Join("/users/win", "AppData", "Roaming", "deca"); got != want {
		t.Fatalf("Windows fallback ConfigDir() = %q, want %q", got, want)
	}
	if got, want := BinDir(), filepath.Join("/users/win", "AppData", "Local", "deca", "bin"); got != want {
		t.Fatalf("Windows fallback BinDir() = %q, want %q", got, want)
	}
}

func TestExpandAndSanitize(t *testing.T) {
	origGetenv := getenvFunc
	defer func() { getenvFunc = origGetenv }()
	getenvFunc = func(k string) string {
		if k == "HOME" {
			return "/home/alice"
		}
		return ""
	}

	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"~", "/home/alice"},
		{"~/.local/bin", filepath.Join("/home/alice", ".local", "bin")},
		{"$HOME/.local/bin", filepath.Join("/home/alice", ".local", "bin")},
		{`"${HOME}/.local/bin"`, filepath.Join("/home/alice", ".local", "bin")},
		{"'/opt/tools/bin'", "/opt/tools/bin"},
	}
	for _, tc := range cases {
		if got := Expand(tc.in); got != tc.want {
			t.Errorf("Expand(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if got := SanitizeSegment("v1.0/beta:1"); got != "v1.0_beta_1" {
		t.Errorf("SanitizeSegment() = %q", got)
	}
	if got := SanitizeSegment(".."); got != "_" {
		t.Errorf("SanitizeSegment(..) = %q, want _", got)
	}
	if got := SanitizeSegment(" "); got != "_" {
		t.Errorf("SanitizeSegment(blank) = %q, want _", got)
	}
}

func TestAtomicWriteFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "nested", "state.json")

	if err := AtomicWriteFile(target, []byte(`{"v":1}`), 0644); err != nil {
		t.Fatalf("AtomicWriteFile first write failed: %v", err)
	}
	if err := AtomicWriteFile(target, []byte(`{"v":2}`), 0644); err != nil {
		t.Fatalf("AtomicWriteFile overwrite failed: %v", err)
	}

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(got) != `{"v":2}` {
		t.Fatalf("content = %q, want %q", string(got), `{"v":2}`)
	}
}
