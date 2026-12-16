# Model Pricing Data

与参考项目 sub2api 对齐的模型单价数据。

## 来源

- 官方参考价：[models.dev](https://models.dev)（MIT，版权声明见 `models_dev_LICENSE`）
  - 运行时：`pricing.modelsDevURL`，默认 `https://models.dev/api.json`
  - 本地缓存：`pricing.dataDir/models_dev_prices.json` + `models_dev_prices.etag`（只存原厂平台的有价模型）
  - 内置快照：本目录 `models_dev_snapshot.json`
- LiteLLM 价目表：`pricing.remoteURL`，默认
  `https://raw.githubusercontent.com/Wei-Shaw/model-price-repo/main/model_prices_and_context_window.json`
  - 本地缓存：`pricing.dataDir/model_prices_and_context_window.json`
  - 内置回退：本目录 `default_prices.json`
- 硬编码回退：`pricing.go` 中 `seedFallbackPrices` / `fallbackForModel`，只保留 models.dev 与 LiteLLM 都没有的型号。

## 解析顺序

1. DB 价格覆盖（`model_price_overrides`）
2. models.dev 原厂价（按 `modelsDevFirstPartyProviders` 顺序决定同名模型归属）；缺的字段由 LiteLLM 同名条目补齐，来源记为 `models.dev:<平台>/<模型>+litellm`
3. LiteLLM 表；图片 / 按次等非 token 计费模式的条目直接以 LiteLLM 为准
4. 硬编码家族回退（Grok、DeepSeek 别名先落到 models.dev / LiteLLM 的主型号）

## 更新

- LiteLLM：服务启动时读取本地缓存并校验远程哈希，之后每 `pricing.hashCheckIntervalMinutes`
  分钟检查一次，哈希变化即下载、写缓存并热更新内存价目。
- models.dev：启动后在后台同步，之后每 `pricing.modelsDevIntervalHours` 小时用 `If-None-Match`
  条件请求一次；返回 304 不做任何事，返回 200 且解析出原厂价格时整体替换内存索引并落盘。
- 远程同步关闭或失败时继续使用缓存和内置数据。

可在配置文件中调整：

```yaml
pricing:
  enabled: true
  remoteURL: https://raw.githubusercontent.com/Wei-Shaw/model-price-repo/main/model_prices_and_context_window.json
  hashURL: https://raw.githubusercontent.com/Wei-Shaw/model-price-repo/main/model_prices_and_context_window.sha256
  dataDir: ./data
  hashCheckIntervalMinutes: 10
  modelsDevURL: https://models.dev/api.json
  modelsDevIntervalHours: 6
```

手工更新内置 LiteLLM 回退表时：

```bash
# 从参考项目同步（精选子集，DeepSeek 较少）
cp tmp/sub2api/backend/resources/model-pricing/model_prices_and_context_window.json \
  backend/gateway/pricing/default_prices.json

# 再从 LiteLLM 主表补全 litellm_provider=deepseek 条目与常见别名
# （见仓库内补价脚本或手工合并 /tmp litellm json）
```

### 刷新内置 models.dev 快照

```bash
curl -sS -o /tmp/api.json https://models.dev/api.json
python3 - <<'EOF'
import json
d = json.load(open('/tmp/api.json'))
first = ['openai','anthropic','google','xai','deepseek','mistral','moonshotai','zhipuai','minimax','alibaba']
snap = {}
for p in first:
    ms = {}
    for k, v in d[p]['models'].items():
        c = v.get('cost')
        if not c or c.get('input') is None:
            continue
        e = {'cost': {kk: c[kk] for kk in ('input','output','cache_read','cache_write','reasoning','input_audio','output_audio','tiers') if kk in c}}
        if v.get('status'):
            e['status'] = v['status']
        ms[k] = e
    snap[p] = {'models': ms}
open('backend/gateway/pricing/models_dev_snapshot.json', 'w').write(json.dumps(snap, separators=(',', ':'), sort_keys=True) + '\n')
EOF
```
