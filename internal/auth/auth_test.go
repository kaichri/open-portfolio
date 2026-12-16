package auth

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dev.openportfolio/app/internal/db"
)

const testLowCostHash = "$argon2id$v=19$m=19456,t=1,p=1$hOefkFUnv3a4W8PsRHAT5g$DqySeaVaTF32bKrplhjSTvZZBVcZimSMRouiaVhc40s"
const testLowCostPassword = "M5-Synthetic-Test-Passphrase-2026!"

func TestPasswordHashingPolicyAndVerification(t *testing.T) {
	if err := ValidatePasswordPolicy("short"); err == nil {
		t.Fatal("short password must be rejected")
	}
	if _, err := HashPassword("            "); err == nil {
		t.Fatal("whitespace-only password must be rejected")
	}
	encoded, err := HashPassword("Synthetic-M5-Passphrase-2026!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !strings.HasPrefix(encoded, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("unexpected PHC format: %s", encoded)
	}
	if strings.Contains(encoded, "Synthetic-M5-Passphrase-2026!") {
		t.Fatal("encoded hash must never contain plaintext password")
	}
	ok, err := VerifyPassword(encoded, "Synthetic-M5-Passphrase-2026!")
	if err != nil || !ok {
		t.Fatalf("correct password rejected: ok=%v err=%v", ok, err)
	}
	ok, err = VerifyPassword(encoded, "wrong-password-123")
	if err != nil || ok {
		t.Fatalf("wrong password accepted: ok=%v err=%v", ok, err)
	}
	if _, err := ParsePasswordHash("$argon2id$v=19$m=8192,t=1,p=1$aaaa$bbbb"); err == nil {
		t.Fatal("weak Argon2id parameters must be rejected")
	}
	if _, err := ParsePasswordHash("$argon2id$v=19$m=19456,t=1,p=1$notbase64!$alsobad"); err == nil {
		t.Fatal("malformed base64 must be rejected")
	}
	if _, err := ParsePasswordHash("plaintext"); err == nil {
		t.Fatal("malformed hash must be rejected")
	}
	fp1, err := CredentialFingerprint(encoded)
	if err != nil || len(fp1) != 64 {
		t.Fatalf("fingerprint: %q err=%v", fp1, err)
	}
	fp2, _ := CredentialFingerprint(encoded)
	if fp1 != fp2 {
		t.Fatal("fingerprint must be stable")
	}
}

func TestLoginLimiterSlidingWindowAndSuccessReset(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	limiter := NewLoginLimiter(func() time.Time { return now })
	limiter.Configure(2, 4, 10*time.Minute)

	if allowed, _ := limiter.Check("a"); !allowed {
		t.Fatal("initial attempt must be allowed")
	}
	limiter.RecordFailure("a")
	now = now.Add(time.Minute)
	limiter.RecordFailure("a")
	allowed, retry := limiter.Check("a")
	if allowed || retry != 9*time.Minute {
		t.Fatalf("expected lockout with 9m retry, got allowed=%v retry=%v", allowed, retry)
	}
	now = now.Add(9 * time.Minute)
	if allowed, _ := limiter.Check("a"); !allowed {
		t.Fatal("client should unlock after sliding window")
	}
	limiter.RecordFailure("a")
	limiter.RecordSuccess("a")
	if allowed, _ := limiter.Check("a"); !allowed {
		t.Fatal("success must clear client failures")
	}
	// Global limit spans clients.
	limiter.RecordFailure("b")
	limiter.RecordFailure("c")
	limiter.RecordFailure("d")
	allowed, retry = limiter.Check("e")
	if allowed || retry <= 0 {
		t.Fatalf("global limit should block new client, got allowed=%v retry=%v", allowed, retry)
	}
}

func TestSessionLifecycleRotationExpiryAndCredentialBinding(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "auth.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }
	svc, err := NewService(store, Options{PasswordHash: testLowCostHash, SessionTTL: time.Hour, Now: nowFn})
	if err != nil {
		t.Fatal(err)
	}
	if !svc.VerifyPassword(testLowCostPassword) || svc.VerifyPassword("wrong") {
		t.Fatal("password verification mismatch")
	}

	rawToken, sess, err := svc.CreateSession(ctx, "test-agent")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if rawToken == "" || sess.CSRF == "" || sess.ID == "" {
		t.Fatalf("empty session fields: %+v", sess)
	}
	var storedHash string
	if err := store.ReadDB().QueryRowContext(ctx, `SELECT token_hash FROM owner_sessions WHERE id = ?`, sess.ID).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if storedHash == rawToken || storedHash != hashSessionToken(rawToken) {
		t.Fatalf("raw token must not be persisted; stored=%q", storedHash)
	}
	lookedUp, err := svc.LookupSession(ctx, rawToken)
	if err != nil || lookedUp.ID != sess.ID || lookedUp.CSRF != sess.CSRF {
		t.Fatalf("LookupSession: %+v err=%v", lookedUp, err)
	}
	if err := svc.RevokeSession(ctx, rawToken); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.LookupSession(ctx, rawToken); err != ErrNoSession {
		t.Fatalf("revoked session should fail lookup, got %v", err)
	}

	raw2, _, err := svc.CreateSession(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(61 * time.Minute)
	if _, err := svc.LookupSession(ctx, raw2); err != ErrNoSession {
		t.Fatalf("expired session should fail lookup, got %v", err)
	}

	// Credential rotation invalidates existing sessions via fingerprint binding.
	raw3, _, err := svc.CreateSession(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	rotatedHash := "$argon2id$v=19$m=65536,t=3,p=2$KlIs8Tagezc7P39dxNEmEg$7KhT9gAfKTNsykNt9F9YDGrsICWV16UWgnUGCqEZk6Y"
	svc2, err := NewService(store, Options{PasswordHash: rotatedHash, SessionTTL: time.Hour, Now: nowFn})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc2.LookupSession(ctx, raw3); err != ErrNoSession {
		t.Fatalf("session must be invalid after credential change, got %v", err)
	}
}
