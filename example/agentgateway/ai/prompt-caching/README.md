# ai/prompt-caching

使用本地 Anthropic Messages mock 检查 system、倒数第二条 message、tools 的 cache_control 插入，以及已有 client marker 时不自动补标记。当前源码支持 Anthropic，API 中 Bedrock-only 注释已滞后。minTokens=0 只为小样例可观察。测试证明网关发送的缓存标记，不证明厂商缓存命中、延迟改善或计费收益。

## 既有 Route 接线

既有 `/v1/messages` Route rule 须仅引用 `nettest-cache-backend`；保持该 upstream path，或明确配置 provider path。

本目录不创建或修改 Gateway/HTTPRoute。运行前修改共享 [target](<../../base/target.yaml>) 的 `spec.namespace.name` 为既有 Route namespace（Existing），以及 `outputs.gatewayURL.expression` 为执行器可达入口；如需 Host 匹配，在本目录 [source](<source.yaml>) 添加相应 Host header。保持目标 URL 的协议与证书验证符合环境。

渲染与离线检查（nettest-operator 根目录）：

```bash
kubectl kustomize example/agentgateway/ai/prompt-caching
go test ./example/agentgateway -v
```

准备 route、镜像、连接 Secret 后才能 apply。独立运行，先保存结果再删除 HTTPSource，等待清理完成后删除 TestTarget；共享 namespace、既有 Gateway/Route 不删除。详见[总说明](<../../README.md>)。
