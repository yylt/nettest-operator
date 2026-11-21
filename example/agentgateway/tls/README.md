# tls

Pod initContainer 运行时生成 1 天自签名证书（无私钥入库），两个 Backend 指向相同 TLS mock。显式 insecureSkipVerify=All 应成功且 mock 报告 tls=true；默认严格信任应拒绝未知 CA，预期 gateway 502。后者需结合握手错误日志确认，单独 502 不足以归因。未覆盖受信 CA/SAN/mTLS/前端 TLS；生产禁止使用 All。证书镜像与 Python 镜像须事前核实可拉取。

## 既有 Route 接线

既有 `/nettest/tls-insecure` 规则引用 `nettest-tls-backend`；`/nettest/tls-strict` 引用 `nettest-tls-strict-backend`。

本目录不创建或修改 Gateway/HTTPRoute。运行前修改共享 [target](<../base/target.yaml>) 的 `spec.namespace.name` 为既有 Route namespace（Existing），以及 `outputs.gatewayURL.expression` 为执行器可达入口；如需 Host 匹配，在本目录 [source](<source.yaml>) 添加相应 Host header。保持目标 URL 的协议与证书验证符合环境。

渲染与离线检查（nettest-operator 根目录）：

```bash
kubectl kustomize example/agentgateway/tls
go test ./example/agentgateway -v
```

准备 route、镜像、连接 Secret 后才能 apply。独立运行，先保存结果再删除 HTTPSource，等待清理完成后删除 TestTarget；共享 namespace、既有 Gateway/Route 不删除。详见[总说明](<../README.md>)。
