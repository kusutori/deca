package cache

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCacheGetPathAndLosslessHyphenRepos(t *testing.T) {
	c := NewCacheAt(t.TempDir())

	p := c.GetPath("eza-community/eza", "v0.18.0", "eza-linux.tar.gz")
	want := filepath.Join(c.RootDir, "eza-community", "eza", "v0.18.0", "eza-linux.tar.gz")
	if p != want {
		t.Fatalf("GetPath = %q, want %q", p, want)
	}

	// Put & round-trip ListEntries must preserve hyphen in owner/repo!
	src := filepath.Join(t.TempDir(), "eza-linux.tar.gz")
	if err := os.WriteFile(src, []byte("payload"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Put("eza-community/eza", "v0.18.0", "eza-linux.tar.gz", src); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	if !c.Exists("eza-community/eza", "v0.18.0", "eza-linux.tar.gz") {
		t.Fatal("expected cached entry to exist")
	}

	entries, err := c.ListEntries()
	if err != nil {
		t.Fatalf("ListEntries failed: %v", err)
	}
	if len(entries) != 1 || entries[0].Repo != "eza-community/eza" || entries[0].Version != "v0.18.0" || entries[0].AssetName != "eza-linux.tar.gz" {
		t.Fatalf("unexpected entries: %+v", entries)
	}

	// CleanOrphans must KEEP referenced hyphenated repo and REMOVE unreferenced ones.
	src2 := filepath.Join(t.TempDir(), "old.tar.gz")
	_ = os.WriteFile(src2, []byte("orphan"), 0644)
	if _, err := c.Put("sharkdp/bat", "v0.23.0", "old.tar.gz", src2); err != nil {
		t.Fatal(err)
	}

	referenced := map[string]struct{}{
		"eza-community/eza/v0.18.0/eza-linux.tar.gz": {},
	}
	if err := c.CleanOrphans(referenced); err != nil {
		t.Fatalf("CleanOrphans failed: %v", err)
	}
	if !c.Exists("eza-community/eza", "v0.18.0", "eza-linux.tar.gz") {
		t.Fatal("referenced hyphenated repo was wrongly deleted by CleanOrphans")
	}
	if c.Exists("sharkdp/bat", "v0.23.0", "old.tar.gz") {
		t.Fatal("orphan entry should have been removed")
	}
}

func TestCacheSizeCountRemoveClean(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("XDG_CACHE_HOME", "")

	c := NewCache()
	if err := c.EnsureDir(); err != nil {
		t.Fatalf("EnsureDir failed: %v", err)
	}

	src := filepath.Join(t.TempDir(), "tool.bin")
	if err := os.WriteFile(src, []byte("1234567890"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Put("owner/tool", "v1.0.0", "tool.bin", src); err != nil {
		t.Fatalf("Put failed: %v", err)
	}

	if size, err := c.Size(); err != nil || size != 10 {
		t.Fatalf("Size = (%d, %v), want (10, nil)", size, err)
	}
	if count, err := c.Count(); err != nil || count != 1 {
		t.Fatalf("Count = (%d, %v), want (1, nil)", count, err)
	}

	if err := c.Remove("owner/tool", "v1.0.0", "tool.bin"); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	if c.Exists("owner/tool", "v1.0.0", "tool.bin") {
		t.Fatal("expected entry removed")
	}

	if _, err := c.Put("owner/tool", "v1.0.0", "tool.bin", src); err != nil {
		t.Fatal(err)
	}
	if err := c.Clean(); err != nil {
		t.Fatalf("Clean failed: %v", err)
	}
	if count, err := c.Count(); err != nil || count != 0 {
		t.Fatalf("after Clean Count = (%d, %v)", count, err)
	}
	if size, err := c.Size(); err != nil || size != 0 {
		t.Fatalf("after Clean Size = (%d, %v)", size, err)
	}
}
