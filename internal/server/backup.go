package server

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"wherare/internal/buildinfo"
	"wherare/internal/protocol"
	"wherare/internal/store"
)

const (
	maxBackupFileSize  = 1 << 30
	maxBackupTotalSize = 2 << 30
)

type backupManifest struct {
	App       string    `json:"app"`
	Version   string    `json:"version"`
	Protocol  int       `json:"protocol"`
	CreatedAt time.Time `json:"created_at"`
	Group     string    `json:"group"`
	Database  string    `json:"database"`
}

func Backup(ctx context.Context, dataDir, outPath string) error {
	dbPath := filepath.Join(dataDir, "wherare.db")
	if _, err := os.Stat(dbPath); err != nil {
		return fmt.Errorf("服务器数据不存在: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o700); err != nil {
		return err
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
		return err
	}
	now := time.Now().UTC()

	snap, err := os.CreateTemp(filepath.Dir(outPath), ".wherare-snapshot-*.db")
	if err != nil {
		return err
	}
	snapPath := snap.Name()
	_ = snap.Close()
	if err := os.Remove(snapPath); err != nil {
		return err
	}
	defer os.Remove(snapPath)
	if err := st.VacuumInto(ctx, snapPath); err != nil {
		return err
	}

	archive, err := os.CreateTemp(filepath.Dir(outPath), ".wherare-backup-*.tar.gz")
	if err != nil {
		return err
	}
	archivePath := archive.Name()
	defer os.Remove(archivePath)
	if err := archive.Chmod(0o600); err != nil {
		_ = archive.Close()
		return err
	}

	gz := gzip.NewWriter(archive)
	tw := tar.NewWriter(gz)
	writeErr := func() error {
		manifest, err := json.MarshalIndent(backupManifest{
			App: buildinfo.AppName, Version: buildinfo.Version,
			Protocol: protocol.ProtocolVersion, CreatedAt: now,
			Group: group.Name, Database: "wherare.db",
		}, "", "  ")
		if err != nil {
			return err
		}
		manifest = append(manifest, '\n')
		if err := tw.WriteHeader(&tar.Header{
			Name: "manifest.json", Mode: 0o600, Size: int64(len(manifest)),
			ModTime: now, Typeflag: tar.TypeReg,
		}); err != nil {
			return err
		}
		if _, err := tw.Write(manifest); err != nil {
			return err
		}
		if err := addTarFile(tw, "wherare.db", snapPath, now); err != nil {
			return err
		}
		for _, rel := range []string{"config.toml", "tls/ca.crt", "tls/ca.key", "tls/server.crt", "tls/server.key"} {
			src := filepath.Join(dataDir, filepath.FromSlash(rel))
			if _, err := os.Stat(src); err != nil {
				return fmt.Errorf("备份缺少必要文件 %s: %w", rel, err)
			}
			if err := addTarFile(tw, rel, src, now); err != nil {
				return err
			}
		}
		if err := tw.Close(); err != nil {
			return err
		}
		return gz.Close()
	}()
	if writeErr != nil {
		_ = archive.Close()
		return writeErr
	}
	if err := archive.Sync(); err != nil {
		_ = archive.Close()
		return err
	}
	if err := archive.Close(); err != nil {
		return err
	}
	if err := os.Chmod(archivePath, 0o600); err != nil {
		return err
	}
	if _, err := os.Stat(outPath); err == nil {
		if err := os.Remove(outPath); err != nil {
			return err
		}
	}
	if err := os.Rename(archivePath, outPath); err != nil {
		return err
	}
	return os.Chmod(outPath, 0o600)
}

func addTarFile(tw *tar.Writer, name, src string, modTime time.Time) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	header, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	header.Name = name
	header.Mode = 0o600
	header.ModTime = modTime
	if err := tw.WriteHeader(header); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}

// Restore extracts a backup into a stopped data directory. targetPath may be
// empty or, with force, an existing directory that is moved aside.
func Restore(ctx context.Context, archivePath, targetPath string, force bool) (string, error) {
	if _, err := os.Stat(archivePath); err != nil {
		return "", fmt.Errorf("备份文件不可用: %w", err)
	}
	targetPath, err := filepath.Abs(targetPath)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(targetPath); err == nil {
		if err := ensureServerStopped(targetPath); err != nil {
			return "", err
		}
		entries, err := os.ReadDir(targetPath)
		if err != nil {
			return "", err
		}
		if len(entries) > 0 && !force {
			return "", errors.New("目标数据目录不是空的；请确认服务端已停止并使用 --force 覆盖")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	parent := filepath.Dir(targetPath)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	tmpDir, err := os.MkdirTemp(parent, ".wherare-restore-*")
	if err != nil {
		return "", err
	}
	_ = os.Chmod(tmpDir, 0o700)
	defer os.RemoveAll(tmpDir)
	if err := extractBackup(archivePath, tmpDir); err != nil {
		return "", err
	}
	for _, rel := range []string{"wherare.db", "config.toml", "tls/ca.crt", "tls/ca.key", "tls/server.crt", "tls/server.key"} {
		if _, err := os.Stat(filepath.Join(tmpDir, filepath.FromSlash(rel))); err != nil {
			return "", fmt.Errorf("备份缺少必要文件 %s: %w", rel, err)
		}
	}
	st, err := store.Open(filepath.Join(tmpDir, "wherare.db"))
	if err != nil {
		return "", fmt.Errorf("备份数据库无法打开: %w", err)
	}
	checkErr := st.IntegrityCheck(ctx)
	if checkErr == nil {
		if _, err := st.GetGroup(ctx); err != nil {
			checkErr = err
		}
	}
	if checkErr == nil {
		admins, err := st.CountActiveAdmins(ctx)
		if err != nil {
			checkErr = err
		} else if admins == 0 {
			checkErr = errors.New("备份中没有可用的管理员")
		}
	}
	_ = st.Close()
	if checkErr != nil {
		return "", fmt.Errorf("备份校验失败: %w", checkErr)
	}
	_ = os.Remove(filepath.Join(tmpDir, "server.lock"))
	_ = os.Remove(filepath.Join(tmpDir, "wherare.db-wal"))
	_ = os.Remove(filepath.Join(tmpDir, "wherare.db-shm"))

	oldPath := ""
	if _, err := os.Stat(targetPath); err == nil {
		entries, _ := os.ReadDir(targetPath)
		if force && len(entries) > 0 {
			oldPath = targetPath + ".pre-restore-" + time.Now().Format("20060102-150405")
			for i := 1; ; i++ {
				if _, err := os.Stat(oldPath); errors.Is(err, os.ErrNotExist) {
					break
				}
				oldPath = fmt.Sprintf("%s.pre-restore-%s-%d", targetPath, time.Now().Format("20060102-150405"), i)
			}
			if err := os.Rename(targetPath, oldPath); err != nil {
				return "", fmt.Errorf("移动原数据目录失败: %w", err)
			}
		} else {
			if err := os.Remove(targetPath); err != nil {
				return "", fmt.Errorf("删除空的数据目录失败: %w", err)
			}
		}
	}
	if err := os.Rename(tmpDir, targetPath); err != nil {
		if oldPath != "" {
			_ = os.Rename(oldPath, targetPath)
		}
		return "", fmt.Errorf("安装恢复的数据失败: %w", err)
	}
	_ = os.Chmod(targetPath, 0o700)
	return oldPath, nil
}

func ensureServerStopped(dataDir string) error {
	lockPath := filepath.Join(dataDir, "server.lock")
	if _, err := os.Stat(lockPath); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	lock := flock.New(lockPath)
	locked, err := lock.TryLock()
	if err != nil {
		return fmt.Errorf("检查服务端是否停止失败: %w", err)
	}
	if !locked {
		return errors.New("该数据目录正被 Wherare 服务端占用；请先停止服务端")
	}
	_ = lock.Unlock()
	return nil
}

func extractBackup(archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("备份不是有效的 gzip 文件: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("读取备份归档失败: %w", err)
		}
		if hdr.Name == "" {
			continue
		}
		name := strings.ReplaceAll(hdr.Name, "\\", "/")
		clean := filepath.ToSlash(filepath.Clean(name))
		if clean == "." {
			continue
		}
		if strings.HasPrefix(clean, "../") || clean == ".." || strings.HasPrefix(clean, "/") || filepath.IsAbs(clean) {
			return fmt.Errorf("备份包含不安全的路径 %q", hdr.Name)
		}
		if clean == "server.lock" {
			continue
		}
		target := filepath.Join(destDir, filepath.FromSlash(clean))
		rel, err := filepath.Rel(destDir, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("备份包含不安全的路径 %q", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 || hdr.Size > maxBackupFileSize {
				return fmt.Errorf("备份文件 %q 大小异常", hdr.Name)
			}
			total += hdr.Size
			if total > maxBackupTotalSize {
				return errors.New("备份解压后的总大小超过限制")
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(out, tr)
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			if err := os.Chmod(target, 0o600); err != nil {
				return err
			}
		default:
			return fmt.Errorf("备份包含不支持的条目类型 %q", hdr.Name)
		}
	}
	return nil
}
