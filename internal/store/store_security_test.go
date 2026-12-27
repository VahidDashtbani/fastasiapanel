package store

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestStoreValidateAPITokenReadLock(t *testing.T) {
	st := &Store{
		state: State{
			APITokens: []APIToken{
				{
					Token: HashAPIToken("secret-tok"),
					Scope: "read",
				},
			},
		},
	}

	now := time.Now().UnixMilli()
	if !st.ValidateAPIToken("secret-tok", "read", now) {
		t.Fatal("expected valid token with matching scope to succeed")
	}
	if st.ValidateAPIToken("secret-tok", "write", now) {
		t.Fatal("expected valid token with missing scope to fail")
	}
	if st.ValidateAPIToken("wrong-tok", "read", now) {
		t.Fatal("expected invalid token to fail")
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				if !st.ValidateAPIToken("secret-tok", "read", now) {
					t.Errorf("concurrent ValidateAPIToken returned false")
				}
			}
		}()
	}
	wg.Wait()
}

func TestJSONBackendSaveDurable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	jb := &jsonBackend{path: path}

	want := State{
		Settings: map[string]string{
			"panel_title": "FastAsiaPanel",
		},
	}
	if err := jb.Save(State{}, want); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected file mode 0600, got %o", info.Mode().Perm())
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("expected temp file to be removed after rename")
	}

	got, err := jb.Load()
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if got.Settings["panel_title"] != "FastAsiaPanel" {
		t.Fatalf("unexpected loaded value: %q", got.Settings["panel_title"])
	}
}
