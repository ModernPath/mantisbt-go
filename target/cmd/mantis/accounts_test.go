package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCase 21a2e678-1c6f-467e-b55e-7ee685911800
func TestReadAccountsKeepsProtectedFlag(t *testing.T) {
	file := filepath.Join(t.TempDir(), "accounts.json")
	raw := `[
		{"id": "guarded", "username": "guarded", "display_name": "Guarded", "bcrypt": "x", "enabled": true, "protected": true},
		{"id": "ordinary", "username": "ordinary", "display_name": "Ordinary", "bcrypt": "x", "enabled": true}
	]`
	if err := os.WriteFile(file, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	accounts, err := readAccounts(file)
	if err != nil {
		t.Fatalf("read account file with protected: %v", err)
	}
	if len(accounts) != 2 {
		t.Fatalf("read %d accounts; want 2", len(accounts))
	}
	// SR-351-0 c:4cba73fc an account file entry with "protected": true is a protected account.
	if accounts[0].ID != "guarded" || !accounts[0].Protected {
		t.Fatalf("account %q protected = %v; want true", accounts[0].ID, accounts[0].Protected)
	}
	// SR-351-0 c:4cba73fc an entry without the field is not protected.
	if accounts[1].ID != "ordinary" || accounts[1].Protected {
		t.Fatalf("account %q protected = %v; want false", accounts[1].ID, accounts[1].Protected)
	}
}
