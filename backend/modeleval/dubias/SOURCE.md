# dubias Go SDK（vendored）

本目录是 dubias（lmfpd）Go SDK 的原样拷贝，用于模型测试库的 `dubias.fingerprint.v1` 用例。

- 来源：https://github.com/Ikaleio/dubias 的 `sdk/go`
- 提交：`6140828b5d2831af20851305f1dbd5758d2b041a`（2026-12-16）
- 代码许可：MIT，Copyright (c) 2026 xqy2006，全文见同目录 `LICENSE`
- 改动：无。只改了所在目录，Go 包名仍为 `lmfpd`；挑战生成、请求构造、数字解析和 `Analyze` 评分逻辑都没有改写。

## 参考数据

评分需要的参考库（`unified_bank.json`、`shared_detector.bin`，上游 `data/` 约 49 MB）**没有**放进本仓库、二进制或镜像：上游仓库里没有找到这些数据的单独许可说明。部署方需要自己提供数据目录，或者开启按需下载。按需下载会从 `https://lm.ikale.io/data/`（或配置的镜像）下载数据，并按 `bundle.json` 记录的解压后 SHA-256 校验。

## 未包含

Tokenizer 探测只有 TypeScript 实现，Go SDK 里没有，本仓库也没有实现。
