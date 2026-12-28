package frp

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/alireza0/s-ui/config"
	"github.com/alireza0/s-ui/logger"
)

const (
	// FRPGitHubURL FRP GitHub下载地址
	FRPGitHubURL = "https://github.com/fatedier/frp/releases/download"
	// DefaultVersion 默认FRP版本
	DefaultVersion = "v0.67.0"
)

// installMu 保证并发的 FRP 安装（下载+解压）串行执行。多个 server 同时启动时，
// 由于最终二进制文件名固定为 frps/frpc（见 GetBinaryPath），并发写同一目标文件
// 会导致文件损坏，故此处加全局锁。
var installMu sync.Mutex

// Downloader FRP下载器
type Downloader struct {
	version string
	arch    string
	osType  string
}

// NewDownloader 创建下载器
func NewDownloader(version string) *Downloader {
	if version == "" {
		version = DefaultVersion
	}

	return &Downloader{
		version: version,
		arch:    runtime.GOARCH,
		osType:  runtime.GOOS,
	}
}

// Download 下载并安装FRP二进制文件
func (d *Downloader) Download(frpType string) error {
	// 串行化安装，防止并发下载写同一个目标二进制文件
	installMu.Lock()
	defer installMu.Unlock()

	tarball := d.getTarballName()

	// 下载压缩包到临时文件
	tempPath := filepath.Join(os.TempDir(), tarball)
	if err := d.downloadAsset(tarball, tempPath); err != nil {
		return fmt.Errorf("failed to download FRP: %v", err)
	}

	// 校验 SHA256（若能获取到 checksums.txt 则强制校验，否则告警并放行）
	if expected, ok := d.fetchExpectedChecksum(tarball); ok {
		if err := verifySHA256(tempPath, expected); err != nil {
			os.Remove(tempPath)
			return fmt.Errorf("checksum verification failed: %v", err)
		}
		logger.Info("FRP checksum verified")
	} else {
		logger.Warning("FRP checksums.txt unavailable, skipping verification")
	}

	// 解压
	logger.Info("Extracting...")
	if err := d.extract(tempPath, frpType); err != nil {
		os.Remove(tempPath)
		return fmt.Errorf("failed to extract: %v", err)
	}

	os.Remove(tempPath)
	logger.Infof("FRP %s installed successfully", frpType)
	return nil
}

// candidateURLs 返回某个 release 资源的候选下载地址列表。
// 优先使用 SUI_FRP_MIRROR 镜像（若配置），再回退到 GitHub 直连。
func (d *Downloader) candidateURLs(asset string) []string {
	direct := fmt.Sprintf("%s/%s/%s", FRPGitHubURL, d.version, asset)
	var urls []string
	if m := config.GetFrpMirror(); m != "" {
		m = strings.TrimRight(m, "/")
		urls = append(urls, m+"/"+direct)
	}
	urls = append(urls, direct)
	return urls
}

// downloadAsset 按候选地址顺序下载资源，直到成功
func (d *Downloader) downloadAsset(asset, dest string) error {
	var lastErr error
	for _, u := range d.candidateURLs(asset) {
		logger.Infof("Downloading FRP from: %s", u)
		if err := httpDownload(u, dest); err != nil {
			logger.Warningf("download failed (%s): %v", u, err)
			lastErr = err
			continue
		}
		return nil
	}
	return fmt.Errorf("all download sources failed, last error: %v", lastErr)
}

// httpDownload 下载单个 URL 到目标文件
func httpDownload(url, dest string) error {
	resp, err := http.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status code: %d", resp.StatusCode)
	}

	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, resp.Body)
	return err
}

// fetchExpectedChecksum 从 release 的 checksums.txt 中查找指定资源的预期 SHA256。
func (d *Downloader) fetchExpectedChecksum(tarball string) (string, bool) {
	asset := fmt.Sprintf("frp_%s_checksums.txt", strings.TrimPrefix(d.version, "v"))
	for _, u := range d.candidateURLs(asset) {
		resp, err := http.Get(u)
		if err != nil {
			continue
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		for _, line := range strings.Split(string(body), "\n") {
			fields := strings.Fields(line)
			// frp checksums.txt 格式: "<sha256>  frp_<ver>_<os>_<arch>.tar.gz"
			if len(fields) == 2 && strings.HasSuffix(fields[1], tarball) {
				return fields[0], true
			}
		}
		// 文件已获取但没有匹配行
		return "", false
	}
	return "", false
}

// verifySHA256 计算文件 SHA256 并与期望值比较
func verifySHA256(path, expected string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if actual != strings.TrimSpace(expected) {
		return fmt.Errorf("expected %s, got %s", expected, actual)
	}
	return nil
}

// getTarballName 获取压缩包文件名
func (d *Downloader) getTarballName() string {
	// runtime.GOARCH 已经是小写并与 frp release 命名一致
	// (amd64 / arm64 / arm / 386 / mips ...)
	versionNoV := strings.TrimPrefix(d.version, "v")
	return fmt.Sprintf("frp_%s_%s_%s.tar.gz", versionNoV, d.osType, d.arch)
}

// extract 解压tar.gz文件
func (d *Downloader) extract(tarPath, frpType string) error {
	// 确保目标目录存在
	binDir := GetFrpBinDir()
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return fmt.Errorf("failed to create bin directory: %v", err)
	}

	// 使用tar命令解压（更可靠）
	extractDir := filepath.Join(os.TempDir(), fmt.Sprintf("frp_extract_%s", frpType))
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		return fmt.Errorf("failed to create extract directory: %v", err)
	}
	defer os.RemoveAll(extractDir)

	// 解压命令
	cmd := fmt.Sprintf("cd %s && tar -xzf %s", extractDir, tarPath)
	if err := runCommand("sh", "-c", cmd); err != nil {
		return fmt.Errorf("failed to extract archive: %v", err)
	}

	// 确定二进制文件名 (frps 或 frpc)
	actualBinaryName := "frps"
	if frpType == "client" {
		actualBinaryName = "frpc"
	}

	// 构造解压后的目录名 (frp_version_os_arch)
	tarballName := d.getTarballName()
	folderName := strings.TrimSuffix(tarballName, ".tar.gz")

	// 源文件路径: extractDir/frp_0.xx.x_linux_amd64/frps
	sourcePath := filepath.Join(extractDir, folderName, actualBinaryName)

	// 目标文件路径
	// 直接放到 binDir/frps
	destPath := filepath.Join(binDir, actualBinaryName)

	// 强制覆盖旧文件（如果有）
	if _, err := os.Stat(destPath); err == nil {
		os.Remove(destPath)
	}

	// 检查源文件是否存在
	if _, err := os.Stat(sourcePath); os.IsNotExist(err) {
		// 尝试其他可能的路径 (兜底逻辑)
		logger.Warningf("Binary not found at standard path: %s, searching...", sourcePath)
		files, _ := os.ReadDir(extractDir)
		for _, f := range files {
			if f.IsDir() && strings.HasPrefix(f.Name(), "frp_") {
				possiblePath := filepath.Join(extractDir, f.Name(), actualBinaryName)
				if _, err := os.Stat(possiblePath); !os.IsNotExist(err) {
					sourcePath = possiblePath
					break
				}
			}
		}
	}

	// 复制文件
	if err := copyFile(sourcePath, destPath); err != nil {
		return fmt.Errorf("failed to copy binary: %v", err)
	}

	// 设置可执行权限
	if err := os.Chmod(destPath, 0755); err != nil {
		return fmt.Errorf("failed to set executable permission: %v", err)
	}

	logger.Infof("FRP binary installed to: %s", destPath)
	return nil
}

// copyFile 复制文件
func copyFile(src, dst string) error {
	sourceFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer sourceFile.Close()

	destFile, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer destFile.Close()

	_, err = io.Copy(destFile, sourceFile)
	return err
}

// IsInstalled 检查FRP是否已安装
func IsInstalled(version, arch, frpType string) bool {
	binaryPath := GetBinaryPath(version, arch, frpType)
	_, err := os.Stat(binaryPath)
	return !os.IsNotExist(err)
}

// GetInstalledVersion 获取已安装的FRP版本
func GetInstalledVersion(frpType string) (string, error) {
	// 通过执行命令获取版本
	// frps --version
	binaryPath := GetBinaryPath("", "", frpType) // 版本架构参数不影响路径生成

	if _, err := os.Stat(binaryPath); os.IsNotExist(err) {
		return "", fmt.Errorf("no installed %s found", frpType)
	}

	cmd := exec.Command(binaryPath, "--version")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to get version: %v", err)
	}

	// 输出通常是 "0.58.1" 或 "frps version 0.58.1"
	// 简单的处理：去除空白字符
	version := strings.TrimSpace(string(out))
	return version, nil
}

// runCommand 执行命令
func runCommand(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
