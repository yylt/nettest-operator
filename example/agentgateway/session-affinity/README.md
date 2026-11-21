# session-affinity

同一优先级组含两个命名 provider，分别将上游 model 设置为 upstream-a/b；mock 在 assistant content 中报告收到的 model，因此不受 gateway 顶层 model 重写影响。每个 session 连续 8 次必须选择同一 provider；不同 session 可以选择同一 provider，不断言均匀分布。此项证明逻辑 provider 粘性，不是跨物理 Pod 分布或故障恢复保证。

## 既有 Route 接线

既有 `/v1/chat/completions` Route rule 须仅引用 `nettest-affinity-backend`。

本目录不创建或修改 Gateway/HTTPRoute。运行前修改共享 [target](<../base/target.yaml>) 的 `spec.namespace.name` 为既有 Route namespace（Existing），以及 `outputs.gatewayURL.expression` 为执行器可达入口；如需 Host 匹配，在本目录 [source](<source.yaml>) 添加相应 Host header。保持目标 URL 的协议与证书验证符合环境。

渲染与离线检查（nettest-operator 根目录）：

```bash
kubectl kustomize example/agentgateway/session-affinity
go test ./example/agentgateway -v
```

准备 route、镜像、连接 Secret 后才能 apply。独立运行，先保存结果再删除 HTTPSource，等待清理完成后删除 TestTarget；共享 namespace、既有 Gateway/Route 不删除。详见[总说明](<../README.md>)。
