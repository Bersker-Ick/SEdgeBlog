package updater

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"golang.org/x/mod/semver"
)

func (d *DockerRuntime) Preflight(ctx context.Context, r updatefeed.Release, b Baseline) []string {
	blocks := []string{}
	var rootFS syscall.Statfs_t
	if syscall.Statfs(d.Registration.Root, &rootFS) != nil {
		return []string{"无法读取宿主可用空间"}
	}
	raw, err := d.command(ctx, "info", "--format", "{{json .}}")
	var info struct {
		DockerRootDir string
		MemTotal      int64
		Architecture  string
		OSType        string
	}
	if err != nil || json.Unmarshal(raw, &info) != nil {
		return []string{"无法读取 Docker 宿主资源"}
	}
	if info.MemTotal < r.Requirements.MemoryBytes {
		blocks = append(blocks, fmt.Sprintf("发行需要至少 %d 字节宿主内存，Docker 宿主提供 %d 字节", r.Requirements.MemoryBytes, info.MemTotal))
	}
	arch := info.Architecture
	if arch == "aarch64" {
		arch = "arm64"
	}
	if arch == "x86_64" {
		arch = "amd64"
	}
	if info.OSType+"/"+arch != b.Platform {
		blocks = append(blocks, "Docker 宿主平台与已登记实例不同")
	}
	var current Generation
	if d.Store.Read("active.json", &current) != nil {
		return []string{"当前部署世代无法读取"}
	}
	var fileBytes, fileCount int64
	for _, name := range []string{"data", "config", "credentials", "console"} {
		source := filepath.Join(d.Registration.Root, name)
		if name == "config" && current.ConfigDirectory != "" {
			source = current.ConfigDirectory
		}
		err := filepath.WalkDir(source, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && entry.Name() == "db-generations" {
				return filepath.SkipDir
			}
			if entry.Name() == "blog.sqlite" || entry.Name() == "blog.sqlite-wal" || entry.Name() == "blog.sqlite-shm" {
				return nil
			}
			st, err := entry.Info()
			if err != nil {
				return err
			}
			if st.Mode().IsRegular() {
				fileBytes += st.Size()
				fileCount++
			}
			return nil
		})
		if err != nil {
			blocks = append(blocks, "备份输入存在不可读取文件")
			break
		}
	}
	var databaseBytes int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		st, err := os.Stat(current.Database + suffix)
		if err == nil {
			databaseBytes += st.Size()
		} else if suffix == "" || !os.IsNotExist(err) {
			blocks = append(blocks, "当前数据库无法读取")
		}
	}
	var expanded int64
	for _, image := range r.Images {
		expanded += image.Platforms[b.Platform].ExpandedBytes
	}
	download := releaseBytes(r, b.Platform)
	requiredRoot := r.Requirements.DiskBytes + fileBytes + 2*databaseBytes + download + expanded
	requiredDocker := expanded
	inodes := r.Requirements.Inodes + fileCount + 128
	var dockerFS syscall.Statfs_t
	if info.DockerRootDir == "" || syscall.Statfs(info.DockerRootDir, &dockerFS) != nil {
		blocks = append(blocks, "无法核对 Docker 数据盘可用空间")
	} else if dockerFS.Fsid == rootFS.Fsid {
		requiredRoot += requiredDocker
	} else {
		free := uint64(dockerFS.Bavail) * uint64(dockerFS.Bsize)
		if requiredDocker < 0 || uint64(requiredDocker) > free {
			blocks = append(blocks, fmt.Sprintf("Docker 数据盘还需至少 %d 字节空间，可用 %d 字节", requiredDocker, free))
		}
		if r.Requirements.Inodes < 0 || uint64(r.Requirements.Inodes) > uint64(dockerFS.Ffree) {
			blocks = append(blocks, "Docker 数据盘文件节点不足")
		}
	}
	available := uint64(rootFS.Bavail) * uint64(rootFS.Bsize)
	if requiredRoot < 0 || uint64(requiredRoot) > available {
		blocks = append(blocks, fmt.Sprintf("下载、检查点和候选库需要至少 %d 字节，可用 %d 字节", requiredRoot, available))
	}
	if inodes < 0 || uint64(inodes) > uint64(rootFS.Ffree) {
		blocks = append(blocks, "剩余文件节点不足以保存检查点")
	}
	docker, err := d.command(ctx, "version", "--format", "{{.Server.Version}}")
	if err != nil {
		blocks = append(blocks, "Docker 服务不可用")
	} else if r.Requirements.MinDockerVersion != "" && semver.Compare("v"+strings.TrimSpace(string(docker)), "v"+r.Requirements.MinDockerVersion) < 0 {
		blocks = append(blocks, "Docker 版本低于发行要求")
	}
	compose, err := d.command(ctx, "compose", "version", "--short")
	if err != nil {
		blocks = append(blocks, "Docker Compose 不可用")
	} else if r.Requirements.MinComposeVersion != "" && semver.Compare("v"+strings.TrimPrefix(strings.TrimSpace(string(compose)), "v"), "v"+r.Requirements.MinComposeVersion) < 0 {
		blocks = append(blocks, "Docker Compose 版本低于发行要求")
	}
	if _, err = os.ReadFile(d.Registration.CredentialFile); err != nil {
		blocks = append(blocks, "维护通道凭据不可读取")
	}
	return blocks
}
