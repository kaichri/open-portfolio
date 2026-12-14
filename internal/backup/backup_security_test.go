package backup_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"dev.openportfolio/app/internal/backup"
	"dev.openportfolio/app/internal/db"
	"dev.openportfolio/app/internal/domain"
)

// K29: VerifyBackup must strictly confine manifest paths inside the backup bundle root,
// rejecting absolute paths and ".." traversal entries.
func TestK29VerifyBackupRejectsTraversalInManifest(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	store, err := db.Open(ctx, filepath.Join(tmp, "app.sqlite"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	res, err := backup.CreateBackup(ctx, store, backup.Options{
		BackupRootDir: filepath.Join(tmp, "backups"),
	})
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}

	// Place a real file outside the backup bundle directory
	outsideFile := filepath.Join(tmp, "backups", "secret-outside.txt")
	outsideBytes := []byte("outside-secret-payload")
	if err := os.WriteFile(outsideFile, outsideBytes, 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	outsideHash := domain.SHA256Hex(outsideBytes)

	// Tamper manifest.json to point a receipt entry outside the bundle via ../
	mPath := filepath.Join(res.BackupDir, "manifest.json")
	raw, err := os.ReadFile(mPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m backup.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	m.ReceiptFiles = map[string]string{
		"../../secret-outside.txt": outsideHash,
	}
	tampered, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(mPath, tampered, 0o600); err != nil {
		t.Fatalf("write tampered manifest: %v", err)
	}

	if _, err := backup.VerifyBackup(ctx, res.BackupDir); err == nil {
		t.Fatalf("K29 FAIL: VerifyBackup accepted a manifest receipt path traversing outside the bundle root (../../secret-outside.txt)")
	}
}

func TestK29VerifyBackupDetectsConfigTamperingAndValidatesInRoot(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	store, err := db.Open(ctx, filepath.Join(tmp, "app.sqlite"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer store.Close()

	cfgFile := filepath.Join(tmp, "sample.conf")
	if err := os.WriteFile(cfgFile, []byte("timezone=Europe/Vienna\n"), 0o600); err != nil {
		t.Fatalf("write cfg: %v", err)
	}

	backupRoot := filepath.Join(tmp, "backups")
	res, err := backup.CreateBackup(ctx, store, backup.Options{
		BackupRootDir: backupRoot,
		ConfigFiles:   []string{cfgFile},
	})
	if err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}

	// Valid bundle inside backupRoot must verify cleanly.
	if _, err := backup.VerifyBackupInRoot(ctx, backupRoot, res.BundleID); err != nil {
		t.Fatalf("VerifyBackupInRoot valid bundle failed: %v", err)
	}
	// Traversal bundleId must be rejected.
	if _, err := backup.VerifyBackupInRoot(ctx, backupRoot, "../"+res.BundleID); err == nil {
		t.Fatalf("VerifyBackupInRoot accepted traversal bundleId")
	}

	// Tamper config file inside bundle -> VerifyBackupInRoot MUST fail!
	if err := os.WriteFile(filepath.Join(res.BackupDir, "config", "sample.conf"), []byte("timezone=UTC\n"), 0o600); err != nil {
		t.Fatalf("tamper config: %v", err)
	}
	if _, err := backup.VerifyBackupInRoot(ctx, backupRoot, res.BundleID); err == nil {
		t.Fatalf("VerifyBackupInRoot failed to detect tampered config/sample.conf")
	}
}
