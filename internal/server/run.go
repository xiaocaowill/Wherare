package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"wherare/internal/buildinfo"
	"wherare/internal/config"
	"wherare/internal/github"
	"wherare/internal/netcfg"
	"wherare/internal/store"
	"wherare/internal/syncengine"
)

type RunOptions struct {
	DataDir string
	Listen  string
	Logger  *slog.Logger
}

// Run starts the Wherare server and blocks until ctx is cancelled or the HTTP
// server fails. It supports foreground operation on Linux and Windows.
func Run(ctx context.Context, opts RunOptions) error {
	if opts.DataDir == "" {
		return errors.New("data directory is required")
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	if err := os.MkdirAll(opts.DataDir, 0o700); err != nil {
		return fmt.Errorf("create data directory: %w", err)
	}
	_ = os.Chmod(opts.DataDir, 0o700)
	dbPath := filepath.Join(opts.DataDir, "wherare.db")
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.New("服务器尚未初始化，请先运行 wherare server init")
		}
		return err
	}

	instanceLock := flock.New(filepath.Join(opts.DataDir, "server.lock"))
	locked, err := instanceLock.TryLock()
	if err != nil {
		return fmt.Errorf("acquire instance lock: %w", err)
	}
	if !locked {
		return errors.New("数据目录已被另一个 Wherare 服务端进程占用")
	}
	defer func() { _ = instanceLock.Unlock() }()

	cfg, err := config.LoadServerConfig(opts.DataDir)
	if err != nil {
		return err
	}
	listen := cfg.Listen
	if strings.TrimSpace(opts.Listen) != "" {
		listen = opts.Listen
	}
	if listen == "" {
		listen = config.DefaultServerConfig().Listen
	}

	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	group, err := st.GetGroup(ctx)
	if err != nil {
		return errors.New("数据库尚未初始化；请先运行 wherare server init")
	}
	admins, err := st.CountActiveAdmins(ctx)
	if err != nil {
		return err
	}
	if admins == 0 {
		return errors.New("没有可用的管理员账号；请使用 wherare server user 命令修复")
	}
	now := time.Now().UTC()
	_ = st.DeleteExpiredSessions(ctx, now)
	_ = st.DeleteOldSyncRuns(ctx, now.AddDate(0, 0, -90))

	cert, err := netcfg.EnsureCertificate(opts.DataDir, cfg.TLSNames, now)
	if err != nil {
		return err
	}
	tlsConfig, err := netcfg.ServerTLSConfig(opts.DataDir)
	if err != nil {
		return err
	}

	baseURL := strings.TrimSpace(os.Getenv("WHERARE_GITHUB_API_URL"))
	if baseURL == "" {
		baseURL = strings.TrimSpace(os.Getenv("GITHUB_API_URL"))
	}
	gh, err := github.New(strings.TrimSpace(os.Getenv("GITHUB_TOKEN")), baseURL,
		"wherare/"+buildinfo.Version)
	if err != nil {
		return err
	}
	mgr := syncengine.NewManager(st, gh, log)
	mgr.StartScheduler()
	defer mgr.Close()
	app, err := NewApp(st, gh, mgr, log, buildinfo.Version)
	if err != nil {
		return err
	}
	app.SetSessionDays(cfg.SessionDays)

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", listen, err)
	}
	defer ln.Close()
	tlsLn := tls.NewListener(ln, tlsConfig)
	srv := &http.Server{
		Handler:           app.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	serveErr := make(chan error, 1)
	go func() {
		err := srv.Serve(tlsLn)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
			return
		}
		serveErr <- nil
	}()

	log.Info("Wherare server listening",
		"group", group.Name,
		"listen", listen,
		"urls", netcfg.ShareURLs(listen),
		"ca_fingerprint", cert.CAFingerprint,
		"github_mode", gh.Mode(),
		"version", buildinfo.Version,
	)
	select {
	case err := <-serveErr:
		if err != nil {
			return fmt.Errorf("http server: %w", err)
		}
		return nil
	case <-ctx.Done():
	}
	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Warn("graceful shutdown timed out; closing", "error", err)
		_ = srv.Close()
	}
	return nil
}
