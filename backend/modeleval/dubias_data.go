package modeleval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	lmfpd "github.com/bejix/upstream-ops/backend/modeleval/dubias"
)

// ErrDubiasDataMissing dubias 参考数据缺失或校验失败：指纹用例直接记错误，不会静默通过。
var ErrDubiasDataMissing = errors.New("dubias 参考数据不可用")

// dubias 数据文件名（与 SDK readDir 一致）。
const (
	dubiasBankFile     = "unified_bank.json"
	dubiasDetectorFile = "shared_detector.bin"
	// dubiasMaxDownload 单个文件下载上限，防止异常源写满磁盘。
	dubiasMaxDownload = 256 << 20
)

// DubiasDataConfig 参考数据来源。数据不打进二进制或镜像（许可未明确），由部署方提供目录或按需下载。
type DubiasDataConfig struct {
	// Dir 数据目录：需含 unified_bank.json 与 shared_detector.bin。
	Dir string
	// AutoDownload 目录缺数据时是否从 Sources 下载（默认关闭）。
	AutoDownload bool
	// Sources 下载源（以 / 结尾，布局同 lm.ikale.io/data/）；空则用 SDK 默认源。
	Sources []string
	// DetectorSHA256 可选：固定 shared_detector.bin 的期望哈希（解压后内容）。
	DetectorSHA256 string
}

// DubiasLoader 懒加载并缓存 Detector（并发安全；失败不缓存，下次重试）。
type DubiasLoader struct {
	cfg    DubiasDataConfig
	client *http.Client

	mu  sync.Mutex
	det *lmfpd.Detector
	sum string
}

// NewDubiasLoader 构造加载器。
func NewDubiasLoader(cfg DubiasDataConfig) *DubiasLoader {
	cfg.DetectorSHA256 = strings.ToLower(strings.TrimSpace(cfg.DetectorSHA256))
	return &DubiasLoader{cfg: cfg, client: &http.Client{Timeout: 2 * time.Minute}}
}

// DetectorSHA256 已加载 detector 的 SHA-256（未加载为空）。
func (l *DubiasLoader) DetectorSHA256() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.sum
}

// Detector 返回已加载的 Detector；首次调用时读取数据目录，缺失且允许时下载。
func (l *DubiasLoader) Detector(ctx context.Context) (*lmfpd.Detector, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.det != nil {
		return l.det, nil
	}
	dir := strings.TrimSpace(l.cfg.Dir)
	if dir == "" {
		return nil, fmt.Errorf("%w：未配置数据目录（modelEval.dubias.dataDir）", ErrDubiasDataMissing)
	}
	if !dubiasDataPresent(dir) {
		if !l.cfg.AutoDownload {
			return nil, fmt.Errorf("%w：%s 下缺少 %s 或 %s，且未开启按需下载（modelEval.dubias.autoDownload）",
				ErrDubiasDataMissing, dir, dubiasBankFile, dubiasDetectorFile)
		}
		if err := l.download(ctx, dir); err != nil {
			return nil, fmt.Errorf("%w：下载失败：%v", ErrDubiasDataMissing, err)
		}
	}
	sum, err := fileSHA256(filepath.Join(dir, dubiasDetectorFile))
	if err != nil {
		return nil, fmt.Errorf("%w：%v", ErrDubiasDataMissing, err)
	}
	if l.cfg.DetectorSHA256 != "" && sum != l.cfg.DetectorSHA256 {
		return nil, fmt.Errorf("%w：%s 哈希 %s 与配置的 %s 不一致", ErrDubiasDataMissing, dubiasDetectorFile, sum, l.cfg.DetectorSHA256)
	}
	// 评分数据的解码与一致性检查完全交给 SDK（单一本地目录 = 直接读取，不走缓存）
	det, err := lmfpd.Load(ctx, lmfpd.LoadOptions{Sources: []string{dir}})
	if err != nil {
		return nil, fmt.Errorf("%w：%v", ErrDubiasDataMissing, err)
	}
	l.det, l.sum = det, sum
	return det, nil
}

func dubiasDataPresent(dir string) bool {
	for _, name := range []string{dubiasBankFile, dubiasDetectorFile} {
		if st, err := os.Stat(filepath.Join(dir, name)); err != nil || st.IsDir() || st.Size() == 0 {
			return false
		}
	}
	return true
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// dubiasBundle bundle.json 中下载需要的字段；bundle 顶层同时带 built_at / models，可直接作为 unified_bank.json。
type dubiasBundle struct {
	Schema         any `json:"schema"`
	DetectorSchema any `json:"detector_schema"`
	Files          map[string]struct {
		Parts  []string `json:"parts"`
		SHA256 string   `json:"sha256"`
	} `json:"files"`
}

// download 依次尝试各源：下载 bundle 与分片、zstd 解压、按 bundle 记录的解压后 SHA-256 校验，再原子写入。
func (l *DubiasLoader) download(ctx context.Context, dir string) error {
	sources := l.cfg.Sources
	if len(sources) == 0 {
		sources = lmfpd.DefaultDataURLs
	}
	var failures []string
	for _, src := range sources {
		if !strings.HasSuffix(src, "/") {
			src += "/"
		}
		if err := l.downloadFrom(ctx, src, dir); err != nil {
			failures = append(failures, src+"（"+err.Error()+"）")
			continue
		}
		return nil
	}
	return errors.New(strings.Join(failures, "；"))
}

func (l *DubiasLoader) downloadFrom(ctx context.Context, src, dir string) error {
	bundleBytes, err := l.get(ctx, src+"bundle.json")
	if err != nil {
		return err
	}
	var b dubiasBundle
	if err := json.Unmarshal(bundleBytes, &b); err != nil {
		return fmt.Errorf("bundle.json 不是合法 JSON：%v", err)
	}
	if b.Schema != "lmfpd-data-v1" || b.DetectorSchema != "shared-detector-v2" {
		return fmt.Errorf("不支持的数据格式 %v/%v", b.Schema, b.DetectorSchema)
	}
	file, ok := b.Files[dubiasDetectorFile]
	if !ok || len(file.Parts) == 0 || len(file.SHA256) != 64 {
		return errors.New("bundle.json 缺少 detector 分片或哈希")
	}
	want := strings.ToLower(file.SHA256)
	if l.cfg.DetectorSHA256 != "" && want != l.cfg.DetectorSHA256 {
		return fmt.Errorf("源上的 detector 哈希 %s 与配置的 %s 不一致", want, l.cfg.DetectorSHA256)
	}
	var compressed []byte
	for _, part := range file.Parts {
		if strings.ContainsAny(part, `/\`) || strings.Contains(part, "..") {
			return fmt.Errorf("非法分片名 %q", part)
		}
		chunk, err := l.get(ctx, src+"chunks/"+part)
		if err != nil {
			return err
		}
		compressed = append(compressed, chunk...)
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(dubiasMaxDownload))
	if err != nil {
		return err
	}
	detector, err := dec.DecodeAll(compressed, nil)
	dec.Close()
	if err != nil {
		return fmt.Errorf("解压失败：%v", err)
	}
	sum := sha256.Sum256(detector)
	if got := hex.EncodeToString(sum[:]); got != want {
		return fmt.Errorf("detector 哈希校验失败：%s，期望 %s", got, want)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// 先写 detector 再写 bank：bank 存在才算数据齐全，中途失败不会留下「看似完整」的目录
	if err := writeFileAtomic(filepath.Join(dir, dubiasDetectorFile), detector); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, dubiasBankFile), bundleBytes)
}

func (l *DubiasLoader) get(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := l.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("%s HTTP %d", url, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, dubiasMaxDownload+1))
	if err != nil {
		return nil, err
	}
	if len(data) > dubiasMaxDownload {
		return nil, fmt.Errorf("%s 超过下载上限", url)
	}
	return data, nil
}

func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// DubiasDataStatus 参考数据状态（展示用，不触发下载）。
type DubiasDataStatus struct {
	Configured     bool     `json:"configured"`
	Dir            string   `json:"dir"`
	AutoDownload   bool     `json:"auto_download"`
	Sources        []string `json:"sources"`
	Present        bool     `json:"present"`
	Loaded         bool     `json:"loaded"`
	DetectorSHA256 string   `json:"detector_sha256,omitempty"`
	BankBuiltAt    string   `json:"bank_built_at,omitempty"`
	SourceNote     string   `json:"source_note"`
	LicenseNote    string   `json:"license_note"`
	TokenizerNote  string   `json:"tokenizer_note"`
	Note           string   `json:"note"`
}

// DubiasStatus 当前加载器的数据状态。
func DubiasStatus() DubiasDataStatus {
	st := DubiasDataStatus{
		SourceNote:    "dubias（https://github.com/Ikaleio/dubias，提交 6140828b5d2831af20851305f1dbd5758d2b041a）的参考库 unified_bank.json 与 shared_detector.bin",
		LicenseNote:   "SDK 代码为 MIT 许可；参考数据未找到单独许可，因此不随程序或镜像分发，由部署方提供或按需下载",
		TokenizerNote: FingerprintTokenizerNote,
		Note:          FingerprintNote,
		Sources:       []string{},
	}
	l := currentDubiasLoader()
	if l == nil {
		return st
	}
	st.Dir = l.cfg.Dir
	st.Configured = strings.TrimSpace(l.cfg.Dir) != ""
	st.AutoDownload = l.cfg.AutoDownload
	st.Sources = l.cfg.Sources
	if len(st.Sources) == 0 {
		st.Sources = lmfpd.DefaultDataURLs
	}
	st.Present = st.Configured && dubiasDataPresent(l.cfg.Dir)
	l.mu.Lock()
	if l.det != nil {
		st.Loaded = true
		st.DetectorSHA256 = l.sum
		st.BankBuiltAt = l.det.BuiltAt()
	}
	l.mu.Unlock()
	return st
}
