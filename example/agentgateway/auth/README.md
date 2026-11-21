# auth

覆盖 traffic.apiKeyAuthentication Strict 的有效/缺失/错误客户端 key，以及 backend.auth 注入。mock 仅回显 auth_ok 布尔值，不回显凭据；所有 nettest-synthetic-* 均是公开合成测试值，不得替换成生产凭据。JWT/Basic/OAuth 不在本次自动覆盖中。

## 既有 Route 接线

已有 `replace-auth-route` 的 `/nettest` 规则须引用 `nettest-auth-backend`；patch 中 route 名须替换。

本目录不创建或修改 Gateway/HTTPRoute。运行前修改共享 [target](<../base/target.yaml>) 的 `spec.namespace.name` 为既有 Route namespace（Existing），以及 `outputs.gatewayURL.expression` 为执行器可达入口；如需 Host 匹配，在本目录 [source](<source.yaml>) 添加相应 Host header。保持目标 URL 的协议与证书验证符合环境。

渲染与离线检查（nettest-operator 根目录）：

```bash
kubectl kustomize example/agentgateway/auth
go test ./example/agentgateway -v
```

准备 route、镜像、连接 Secret 后才能 apply。独立运行，先保存结果再删除 HTTPSource，等待清理完成后删除 TestTarget；共享 namespace、既有 Gateway/Route 不删除。详见[总说明](<../README.md>)。
