# retry

覆盖 503 后成功、重试耗尽、非重试状态码以及 precondition=false。mock 对每个 request-id 的奇数次返回 503、偶数次返回 200；case 使用不同 id。每轮请求的 request-id 必须全新，或完整清理重建 target 后再运行。断言首次加重试为 2 次、attempts=2 耗尽为 3 次、precondition=false 为 1 次；非重试状态码应只出现 1 次。不把 HTTPSource repeat 当作 gateway retry。

## 既有 Route 接线

已有 `replace-retry-route` 的 `/nettest` 规则须引用 `nettest-retry-backend`（group=agentgateway.dev, kind=AgentgatewayBackend）；修改 patch 中 targetRefs.name 为实际 Route 名。

本目录不创建或修改 Gateway/HTTPRoute。运行前修改共享 [target](<../base/target.yaml>) 的 `spec.namespace.name` 为既有 Route namespace（Existing），以及 `outputs.gatewayURL.expression` 为执行器可达入口；如需 Host 匹配，在本目录 [source](<source.yaml>) 添加相应 Host header。保持目标 URL 的协议与证书验证符合环境。

渲染与离线检查（nettest-operator 根目录）：

```bash
kubectl kustomize example/agentgateway/retry
go test ./example/agentgateway -v
```

准备 route、镜像、连接 Secret 后才能 apply。独立运行，先保存结果再删除 HTTPSource，等待清理完成后删除 TestTarget；共享 namespace、既有 Gateway/Route 不删除。详见[总说明](<../README.md>)。
