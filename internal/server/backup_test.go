package server

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"wherare/internal/config"
	"wherare/internal/netcfg"
	"wherare/internal/protocol"
	"wherare/internal/store"
)

func TestBackupAndRestore(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	src := filepath.Join(t.TempDir(), "server")
	result, err := InitServer(ctx, InitOptions{
		DataDir: src, Listen: "127.0.0.1:17443", GroupName: "Backup Test",
		AdminUsername: "admin", AdminDisplay: "Admin", PasswordHash: "hash",
		SessionDays: 7,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadServerConfig(src)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SessionDays != 7 {
		t.Fatalf("session days = %d", cfg.SessionDays)
	}
	st, err := store.Open(filepath.Join(src, "wherare.db"))
	if err != nil {
		t.Fatal(err)
	}
	group, err := st.GetGroup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	user, err := st.CreateUser(ctx, group.ID, "second", "Second", "hash", false, protocol.RoleMember, now)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := st.CreateRepo(ctx, group.ID, "org/app", "main", false, result.Admin.ID, nil, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWorkItem(ctx, group.ID, protocol.KindBug, "Bug", "body",
		protocol.StatusBugOpen, protocol.PriorityNormal, nil, user.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSettings(ctx, map[string]string{store.SettingMaxCommits: "77"}, &result.Admin.ID, now); err != nil {
		t.Fatal(err)
	}
	_ = repo
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	backupPath := filepath.Join(t.TempDir(), "backup.tar.gz")
	if err := Backup(ctx, src, backupPath); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(backupPath); err != nil {
		t.Fatal(err)
	} else if st.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode = %o", st.Mode().Perm())
	}
	names := listArchive(t, backupPath)
	for _, want := range []string{"manifest.json", "wherare.db", "config.toml",
		"tls/ca.crt", "tls/ca.key", "tls/server.crt", "tls/server.key"} {
		if !names[want] {
			t.Errorf("archive missing %s", want)
		}
	}

	dst := filepath.Join(t.TempDir(), "restored")
	oldPath, err := Restore(ctx, backupPath, dst, false)
	if err != nil {
		t.Fatal(err)
	}
	if oldPath != "" {
		t.Fatalf("unexpected previous path %q", oldPath)
	}
	st, err = store.Open(filepath.Join(dst, "wherare.db"))
	if err != nil {
		t.Fatal(err)
	}
	restoredGroup, err := st.GetGroup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if restoredGroup.Name != "Backup Test" {
		t.Fatalf("group = %+v", restoredGroup)
	}
	members, err := st.ListMembers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 {
		t.Fatalf("members = %d", len(members))
	}
	repos, err := st.ListRepos(ctx, restoredGroup.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 1 || repos[0].FullName != "org/app" {
		t.Fatalf("repos = %+v", repos)
	}
	settings, err := st.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settings.MaxCommits != 77 {
		t.Fatalf("settings = %+v", settings)
	}
	_ = st.Close()
	before, err := netcfg.InspectCertificate(src)
	if err != nil {
		t.Fatal(err)
	}
	after, err := netcfg.InspectCertificate(dst)
	if err != nil {
		t.Fatal(err)
	}
	if before.CAFingerprint != after.CAFingerprint ||
		before.ServerFingerprint != after.ServerFingerprint {
		t.Fatal("restored certificates differ")
	}
	restoredCfg, err := config.LoadServerConfig(dst)
	if err != nil {
		t.Fatal(err)
	}
	if restoredCfg.SessionDays != 7 {
		t.Fatalf("restored session days = %d", restoredCfg.SessionDays)
	}

	// A non-empty target is rejected without --force.
	nonEmpty := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonEmpty, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(ctx, backupPath, nonEmpty, false); err == nil {
		t.Fatal("restore over a non-empty directory should fail without force")
	}
	oldPath, err = Restore(ctx, backupPath, nonEmpty, true)
	if err != nil {
		t.Fatal(err)
	}
	if oldPath == "" {
		t.Fatal("force restore did not preserve the old directory")
	}
	if _, err := os.Stat(filepath.Join(oldPath, "keep.txt")); err != nil {
		t.Fatalf("previous directory was not preserved: %v", err)
	}

	// A locked data directory (a running server) is refused.
	lockedDir := t.TempDir()
	lockPath := filepath.Join(lockedDir, "server.lock")
	if err := os.WriteFile(lockPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lock := flock.New(lockPath)
	ok, err := lock.TryLock()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("could not acquire test lock")
	}
	if _, err := Restore(ctx, backupPath, lockedDir, true); err == nil {
		_ = lock.Unlock()
		t.Fatal("restore over a locked directory should fail")
	}
	_ = lock.Unlock()

	// Path traversal in a malicious archive is rejected.
	traversal := filepath.Join(t.TempDir(), "evil.tar.gz")
	f, err := os.Create(traversal)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "../escape.txt", Mode: 0o600, Size: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gz.Close()
	_ = f.Close()
	if _, err := Restore(ctx, traversal, filepath.Join(t.TempDir(), "evil-target"), false); err == nil {
		t.Fatal("path traversal archive should be rejected")
	}
}

func listArchive(t *testing.T, path string) map[string]bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	names := map[string]bool{}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names[h.Name] = true
	}
	return names
}
