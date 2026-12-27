package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"wherare/internal/config"
	"wherare/internal/netcfg"
	"wherare/internal/protocol"
	"wherare/internal/store"
)

type InitOptions struct {
	DataDir       string
	Listen        string
	GroupName     string
	AdminUsername string
	AdminDisplay  string
	PasswordHash  string
	SessionDays   int
	ExtraTLSNames []string
}

type InitResult struct {
	DataDir   string
	Listen    string
	GroupName string
	Admin     protocol.User
	Cert      netcfg.CertInfo
	Database  string
}

// InitServer creates the data directory, database, default group, first
// administrator, TLS CA/server certificate, and server config.
func InitServer(ctx context.Context, opts InitOptions) (InitResult, error) {
	if opts.DataDir == "" {
		return InitResult{}, errors.New("data directory is required")
	}
	if opts.Listen == "" {
		opts.Listen = config.DefaultServerConfig().Listen
	}
	if opts.GroupName == "" {
		opts.GroupName = config.DefaultServerConfig().GroupName
	}
	if opts.AdminUsername == "" {
		return InitResult{}, errors.New("administrator username is required")
	}
	if opts.PasswordHash == "" {
		return InitResult{}, errors.New("administrator password hash is required")
	}
	if opts.SessionDays == 0 {
		opts.SessionDays = 30
	}
	if opts.SessionDays < 1 || opts.SessionDays > 3650 {
		return InitResult{}, errors.New("session_days must be between 1 and 3650")
	}
	if err := os.MkdirAll(opts.DataDir, 0o700); err != nil {
		return InitResult{}, fmt.Errorf("create data directory: %w", err)
	}
	dbPath := filepath.Join(opts.DataDir, "wherare.db")
	st, err := store.Open(dbPath)
	if err != nil {
		return InitResult{}, err
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		return InitResult{}, err
	}
	group, err := st.GetGroup(ctx)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return InitResult{}, err
	}
	now := time.Now().UTC()
	if errors.Is(err, store.ErrNotFound) {
		group, err = st.CreateGroup(ctx, opts.GroupName, now)
		if err != nil {
			return InitResult{}, err
		}
	}
	admins, err := st.CountActiveAdmins(ctx)
	if err != nil {
		return InitResult{}, err
	}
	if admins > 0 {
		return InitResult{}, errors.New("服务器已经初始化；如需查看信息请使用 server info")
	}
	admin, err := st.CreateUser(ctx, group.ID, opts.AdminUsername, opts.AdminDisplay,
		opts.PasswordHash, true, protocol.RoleLeader, now)
	if err != nil {
		return InitResult{}, err
	}
	cert, err := netcfg.EnsureCertificate(opts.DataDir, opts.ExtraTLSNames, now)
	if err != nil {
		return InitResult{}, err
	}
	cfg := config.ServerConfig{
		Listen: opts.Listen, GroupName: group.Name, SessionDays: opts.SessionDays,
		TLSNames: opts.ExtraTLSNames,
	}
	if err := config.SaveServerConfig(opts.DataDir, cfg); err != nil {
		return InitResult{}, err
	}
	return InitResult{
		DataDir: opts.DataDir, Listen: opts.Listen, GroupName: group.Name,
		Admin: admin, Cert: cert, Database: dbPath,
	}, nil
}
