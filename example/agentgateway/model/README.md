# model

保留 AgentgatewayModel 精确匹配与 transformation 测试；从 mock 返回的 assistant content 读取上游 model，避免顶层 model 被 gateway 还原造成误判。

## 既有 Route 接线

既有 `replace-model-route` 规则 backendRefs 必须为 group=agentgateway.dev、kind=AgentgatewayModel、name="*"，仅一个 backend，PathPrefix 路径匹配。Models 附着到该 Route，替换 patch 中 parentRefs.name。

本目录不创建或修改 Gateway/HTTPRoute。运行前修改共享 [target](<../base/target.yaml>) 的 `spec.namespace.name` 为既有 Route namespace（Existing），以及 `outputs.gatewayURL.expression` 为执行器可达入口；如需 Host 匹配，在本目录 [source](<source.yaml>) 添加相应 Host header。保持目标 URL 的协议与证书验证符合环境。

渲染与离线检查（nettest-operator 根目录）：

```bash
kubectl kustomize example/agentgateway/model
go test ./example/agentgateway -v
```

准备 route、镜像、连接 Secret 后才能 apply。独立运行，先保存结果再删除 HTTPSource，等待清理完成后删除 TestTarget；共享 namespace、既有 Gateway/Route 不删除。详见[总说明](<../README.md>)。
