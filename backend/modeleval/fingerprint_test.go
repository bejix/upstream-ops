package modeleval

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"

	lmfpd "github.com/bejix/upstream-ops/backend/modeleval/dubias"
	"github.com/bejix/upstream-ops/backend/storage"
)

// 夹具：按 SDK 公开的 shared-detector-v2 布局现场编码一个 3 模型的小 detector（不提交二进制、不依赖 49M 数据）。
// 维度取自 SDK：hellinger 355、ordered 74、位置头 355/74/102/220。
const (
	fxHell = 355
	fxOrd  = 74
	fxPos3 = 102
	fxPos4 = 220
)

var fixtureModels = []struct{ ID, Name, Family, FamilyName string }{
	{"claude-sonnet-4-5", "Claude Sonnet 4.5", "claude-sonnet-4", "Claude Sonnet 4"},
	{"gpt-5.1", "GPT-5.1", "gpt-5", "GPT-5"},
	{"kimi-k2", "Kimi K2", "kimi", "Kimi"},
}

type fxEncoder struct {
	floats []float32
	rng    *rand.Rand
}

func (e *fxEncoder) ref(vals []float64) map[string]int {
	off := len(e.floats)
	for _, v := range vals {
		e.floats = append(e.floats, float32(v))
	}
	return map[string]int{"$f32": off, "n": len(vals)}
}

func (e *fxEncoder) rnd(n int, scale, shift float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = shift + scale*(e.rng.Float64()*2-1)
	}
	return out
}

func (e *fxEncoder) ones(n int, v float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func (e *fxEncoder) ms(n int) map[string]any {
	return map[string]any{"mean": e.ref(e.rnd(n, 0.01, 0)), "scale": e.ref(e.ones(n, 1))}
}

func (e *fxEncoder) rows(m, n int) []map[string]int {
	out := make([]map[string]int, m)
	for i := range out {
		out[i] = e.ref(e.rnd(n, 1, 0))
	}
	return out
}

func (e *fxEncoder) bank(n, envs int) map[string]any {
	m := len(fixtureModels)
	env := make([][]map[string]int, envs)
	for i := range env {
		env[i] = e.rows(m, n)
	}
	return map[string]any{
		"feature_mean": e.ref(e.rnd(n, 0.01, 0)), "feature_scale": e.ref(e.ones(n, 1)),
		"nuisance_basis": e.rows(1, n), "centroids": e.rows(m, n), "environment_centroids": env,
	}
}

// writeDubiasFixture 在 dir 写入 unified_bank.json 与 shared_detector.bin，返回 detector 的 SHA-256。
func writeDubiasFixture(t *testing.T, dir string) string {
	t.Helper()
	bank, det := buildDubiasFixture()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, dubiasBankFile), bank, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, dubiasDetectorFile), det, 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(det)
	return hex.EncodeToString(sum[:])
}

func buildDubiasFixture() (bankJSON, detector []byte) {
	const builtAt = "2026-12-16T00:00:00Z"
	e := &fxEncoder{rng: rand.New(rand.NewPCG(7, 7))}
	m := len(fixtureModels)
	full := fxHell + fxOrd
	pos := fxHell + fxOrd + fxPos3 + fxPos4
	ids := make([]string, m)
	counts := make([]float64, m)
	models := make([]map[string]any, m)
	for i, fm := range fixtureModels {
		ids[i] = fm.ID
		counts[i] = float64(100 + i)
		models[i] = map[string]any{"id": fm.ID, "display_name": fm.Name, "family": fm.Family, "family_name": fm.FamilyName, "response_count": counts[i]}
	}
	refs := make([][]map[string]int, m)
	for i := range refs {
		refs[i] = e.rows(4, full)
	}
	calSHA := strings.Repeat("c", 64)
	header := map[string]any{
		"schema": "shared-detector-v2", "base_sha256": strings.Repeat("a", 64), "source_reference_sha256": strings.Repeat("b", 64),
		"bank_built_at": builtAt, "model_ids": ids, "response_counts": e.ref(counts),
		"calibration_sha256": calSHA,
		"calibration": map[string]any{
			"schema": "shared-confidence-v2", "method": "ranking-temperature", "tau": 2.0, "calibration_run": "fixture",
			"binding": map[string]any{"base_sha256": strings.Repeat("a", 64), "reference_sha256": strings.Repeat("b", 64), "model_ids": ids},
		},
		"ranker": map[string]any{
			"head_params": []any{e.ms(fxHell), e.ms(fxOrd)}, "full_params": []any{e.ms(fxHell), e.ms(fxOrd)},
			"lda_weights": e.rows(m, full), "lda_bias": e.ref(e.rnd(m, 0.1, 0)), "references": refs,
			"bank":  map[string]any{"hellinger": e.bank(fxHell, 0), "ordered_blocks": e.bank(fxOrd, 2)},
			"blend": map[string]any{"frequency": 0.7, "positional": 0.3},
			"positional": map[string]any{
				"params":  []any{e.ms(fxHell), e.ms(fxOrd), e.ms(fxPos3), e.ms(fxPos4)},
				"weights": e.rows(m, pos), "bias": e.ref(e.rnd(m, 0.1, 0)),
			},
		},
	}
	hj, _ := json.Marshal(header)
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(hj)))
	buf.Write(hj)
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
	n := len(e.floats)
	planes := make([]byte, 4*n)
	for i, f := range e.floats {
		bits := math.Float32bits(f)
		planes[i] = byte(bits)
		planes[n+i] = byte(bits >> 8)
		planes[2*n+i] = byte(bits >> 16)
		planes[3*n+i] = byte(bits >> 24)
	}
	buf.Write(planes)
	bankJSON, _ = json.Marshal(map[string]any{"built_at": builtAt, "models": models})
	return bankJSON, buf.Bytes()
}

// fakeModelReply 模拟模型的数字回答：高低交替（相邻差值大），能通过 SDK 的序列形状检查。
func fakeModelReply(rng *rand.Rand, count int) string {
	parts := make([]string, count)
	for i := range parts {
		v := 1 + rng.IntN(170)
		if i%2 == 1 {
			v = 186 + rng.IntN(170)
		}
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ", ")
}

func fixtureOutputs(t *testing.T, seed int64) []ModelOutput {
	t.Helper()
	chs, err := fingerprintExecutor{}.Prompts(context.Background(), builtinByKey(FingerprintCaseKey))
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(uint64(seed), 1))
	outs := make([]ModelOutput, len(chs))
	for i, p := range chs {
		outs[i] = ModelOutput{Text: fakeModelReply(rng, p.ExpectedCount), ExpectedCount: p.ExpectedCount}
	}
	return outs
}

func TestFingerprintExecutor_GeneratesChallenges(t *testing.T) {
	c := builtinByKey(FingerprintCaseKey)
	ps, err := fingerprintExecutor{}.Prompts(context.Background(), c)
	if err != nil || len(ps) != 3 {
		t.Fatalf("prompts=%d err=%v", len(ps), err)
	}
	seen := map[int]bool{}
	for _, p := range ps {
		if p.ExpectedCount < 292 || p.ExpectedCount > 332 {
			t.Fatalf("expected count %d out of range", p.ExpectedCount)
		}
		if seen[p.ExpectedCount] {
			t.Fatalf("duplicate count %d", p.ExpectedCount)
		}
		seen[p.ExpectedCount] = true
		if !strings.Contains(p.User, "355") || !strings.Contains(p.User, strconv.Itoa(p.ExpectedCount)) {
			t.Fatalf("prompt should ask for %d numbers in 1-355: %q", p.ExpectedCount, p.User)
		}
		if p.MaxOutputTokens != c.MaxOutputTokens || !p.Stream {
			t.Fatalf("prompt params not copied from case: %+v", p)
		}
	}
	// 每次调用都重新随机
	ps2, _ := fingerprintExecutor{}.Prompts(context.Background(), c)
	if ps2[0].User == ps[0].User && ps2[1].User == ps[1].User && ps2[2].User == ps[2].User {
		t.Fatal("challenges should be regenerated on every run")
	}
}

func TestDubiasParseNumbers(t *testing.T) {
	got := lmfpd.ParseNumbers("好的：12, 400, 7 355 0 1")
	for _, v := range got {
		if v < 1 || v > 355 {
			t.Fatalf("parsed out-of-range %d in %v", v, got)
		}
	}
	if len(got) == 0 {
		t.Fatal("expected numbers to be parsed")
	}
}

func fixtureLoader(t *testing.T) (*DubiasLoader, string) {
	t.Helper()
	dir := t.TempDir()
	sum := writeDubiasFixture(t, dir)
	return NewDubiasLoader(DubiasDataConfig{Dir: dir}), sum
}

func TestFingerprintJudge_ScoresWithFixture(t *testing.T) {
	l, sum := fixtureLoader(t)
	det, err := l.Detector(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if l.DetectorSHA256() != sum {
		t.Fatalf("sha=%s want %s", l.DetectorSHA256(), sum)
	}
	// 挑战每次随机生成，同一组输出复用于各次判定，排名才可比
	outs := fixtureOutputs(t, 1)
	v, err := judgeFingerprint(det, sum, outs, FingerprintExpect{})
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != storage.ModelEvalResultInfo {
		t.Fatalf("no expectation should be info, got %s", v.Status)
	}
	cands, _ := v.Detail["candidates"].([]FingerprintCandidate)
	if len(cands) != 3 || cands[0].Rank != 1 || v.Detail["note"] != FingerprintNote {
		t.Fatalf("bad detail: %+v", v.Detail)
	}
	if v.Detail["decision"] != "scored" {
		t.Fatalf("decision=%v", v.Detail["decision"])
	}
	if _, ok := v.Detail["confidence"].(float64); !ok {
		t.Fatalf("calibrated fixture should give confidence: %+v", v.Detail)
	}
	for i := 1; i < len(cands); i++ {
		if cands[i].Score > cands[i-1].Score {
			t.Fatalf("candidates not sorted: %+v", cands)
		}
	}

	// 期望 = Top-1 的模型族 → pass；期望不在 Top-1 → fail；放宽到 Top-3 → pass
	top1 := cands[0]
	v, err = judgeFingerprint(det, sum, outs, FingerprintExpect{Families: []string{top1.Family}})
	if err != nil || v.Status != storage.ModelEvalResultPass || v.Detail["fingerprint"] != "match" {
		t.Fatalf("expect top1 family: status=%s detail=%v err=%v", v.Status, v.Detail["fingerprint"], err)
	}
	last := cands[len(cands)-1]
	v, _ = judgeFingerprint(det, sum, outs, FingerprintExpect{Families: []string{last.Family}})
	if v.Status != storage.ModelEvalResultFail || v.Detail["fingerprint"] != "mismatch" {
		t.Fatalf("expect last family at top-1 should fail: %s", v.Status)
	}
	v, _ = judgeFingerprint(det, sum, outs, FingerprintExpect{Families: []string{last.Family}, TopK: 3})
	if v.Status != storage.ModelEvalResultPass || v.Detail["matched_rank"] != 3 {
		t.Fatalf("top-3 should match rank 3: %s %v", v.Status, v.Detail["matched_rank"])
	}
}

func TestFingerprintJudge_Unscorable(t *testing.T) {
	l, sum := fixtureLoader(t)
	det, _ := l.Detector(context.Background())
	outs := fixtureOutputs(t, 2)
	for i := range outs {
		outs[i].Text = "抱歉，我不能生成这些数字。"
	}
	if _, err := judgeFingerprint(det, sum, outs, FingerprintExpect{}); err == nil || !strings.Contains(err.Error(), "无法评分") {
		t.Fatalf("text-only replies must not pass silently: %v", err)
	}
	// 程序生成的升序数字：SDK 判 not_model，同样不能静默通过
	for i := range outs {
		parts := make([]string, outs[i].ExpectedCount)
		for j := range parts {
			parts[j] = strconv.Itoa(1 + j%355)
		}
		outs[i].Text = strings.Join(parts, " ")
	}
	if _, err := judgeFingerprint(det, sum, outs, FingerprintExpect{}); err == nil {
		t.Fatal("sorted numbers should be rejected")
	}
}

func TestMatchFingerprint_FamilyRules(t *testing.T) {
	cands := []FingerprintCandidate{
		{Model: "claude-sonnet-4-5", Family: "claude-sonnet-4"},
		{Model: "gpt-5.1", Family: "gpt-5"},
	}
	cases := []struct {
		expect []string
		topK   int
		want   int
	}{
		{[]string{"claude-sonnet-4"}, 0, 1},
		{[]string{"claude-sonnet"}, 0, 1},     // 前缀 + 分隔符
		{[]string{"claude-sonnet-4-5"}, 0, 1}, // 精确模型
		{[]string{"claude-son"}, 0, 0},        // 不是分隔边界
		{[]string{"gpt-5"}, 0, 0},             // 只看 Top-1
		{[]string{"gpt-5"}, 2, 2},             // Top-2
		{[]string{"gpt-50", "kimi"}, 2, 0},    // gpt-50 不匹配 gpt-5
	}
	for _, c := range cases {
		e, err := NormalizeFingerprintExpect(c.expect, c.topK)
		if err != nil {
			t.Fatal(err)
		}
		if got := MatchFingerprint(cands, e); got != c.want {
			t.Fatalf("%v top%d: got %d want %d", c.expect, c.topK, got, c.want)
		}
	}
	if _, err := NormalizeFingerprintExpect(nil, 11); err == nil {
		t.Fatal("top_k > 10 should be rejected")
	}
	e, _ := NormalizeFingerprintExpect([]string{" GPT-5 ", "gpt-5", ""}, 0)
	if len(e.Families) != 1 || e.Families[0] != "gpt-5" {
		t.Fatalf("normalize: %v", e.Families)
	}
}

func TestDubiasLoader_MissingData(t *testing.T) {
	cases := []DubiasDataConfig{
		{},                 // 未配置目录
		{Dir: t.TempDir()}, // 目录为空，未开启下载
	}
	for _, cfg := range cases {
		_, err := NewDubiasLoader(cfg).Detector(context.Background())
		if !errors.Is(err, ErrDubiasDataMissing) {
			t.Fatalf("cfg=%+v: want ErrDubiasDataMissing, got %v", cfg, err)
		}
	}
	// 期望哈希不一致
	dir := t.TempDir()
	writeDubiasFixture(t, dir)
	_, err := NewDubiasLoader(DubiasDataConfig{Dir: dir, DetectorSHA256: strings.Repeat("0", 64)}).Detector(context.Background())
	if !errors.Is(err, ErrDubiasDataMissing) || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("hash mismatch: %v", err)
	}
	// 未设置加载器时判定器返回明确错误
	SetDubiasLoader(nil)
	if _, err := (fingerprintJudge{}).Judge(context.Background(), nil, fixtureOutputs(t, 3)); !errors.Is(err, ErrDubiasDataMissing) {
		t.Fatalf("nil loader: %v", err)
	}
}

// dubiasSource 模拟数据源：bundle.json + zstd 分片。
func dubiasSource(t *testing.T, tamper bool) *httptest.Server {
	t.Helper()
	bank, det := buildDubiasFixture()
	sum := sha256.Sum256(det)
	enc, _ := zstd.NewWriter(nil)
	compressed := enc.EncodeAll(det, nil)
	_ = enc.Close()
	if tamper {
		sum[0] ^= 0xff
	}
	mid := len(compressed) / 2
	parts := map[string][]byte{"d.0.zst": compressed[:mid], "d.1.zst": compressed[mid:]}
	var b map[string]any
	_ = json.Unmarshal(bank, &b)
	b["schema"] = "lmfpd-data-v1"
	b["detector_schema"] = "shared-detector-v2"
	b["files"] = map[string]any{dubiasDetectorFile: map[string]any{"parts": []string{"d.0.zst", "d.1.zst"}, "sha256": hex.EncodeToString(sum[:])}}
	bundle, _ := json.Marshal(b)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/data/bundle.json":
			_, _ = w.Write(bundle)
		case strings.HasPrefix(r.URL.Path, "/data/chunks/"):
			if p, ok := parts[strings.TrimPrefix(r.URL.Path, "/data/chunks/")]; ok {
				_, _ = w.Write(p)
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestDubiasLoader_DownloadVerifiesHash(t *testing.T) {
	srv := dubiasSource(t, false)
	defer srv.Close()
	dir := filepath.Join(t.TempDir(), "dubias")
	l := NewDubiasLoader(DubiasDataConfig{Dir: dir, AutoDownload: true, Sources: []string{srv.URL + "/data/"}})
	det, err := l.Detector(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if det.BuiltAt() != "2026-12-16T00:00:00Z" || !dubiasDataPresent(dir) {
		t.Fatalf("downloaded data not usable: built_at=%s", det.BuiltAt())
	}
	if _, err := judgeFingerprint(det, l.DetectorSHA256(), fixtureOutputs(t, 4), FingerprintExpect{}); err != nil {
		t.Fatalf("score with downloaded data: %v", err)
	}

	bad := dubiasSource(t, true)
	defer bad.Close()
	dir2 := filepath.Join(t.TempDir(), "dubias")
	_, err = NewDubiasLoader(DubiasDataConfig{Dir: dir2, AutoDownload: true, Sources: []string{bad.URL + "/data/"}}).Detector(context.Background())
	if !errors.Is(err, ErrDubiasDataMissing) || !strings.Contains(err.Error(), "哈希校验失败") {
		t.Fatalf("tampered data must fail: %v", err)
	}
	if dubiasDataPresent(dir2) {
		t.Fatal("tampered data must not be written")
	}
	st := fmt.Sprint(err)
	if !strings.Contains(st, bad.URL) {
		t.Fatalf("error should name the source: %s", st)
	}
}
