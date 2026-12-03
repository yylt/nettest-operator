# Agentgateway Policy / Model 配置测试

复用预先准备的 Gateway/HTTPRoute，**不创建、不修改、不删除 Gateway/HTTPRoute**。各目录通过 TestTarget 创建本地 mock、AgentgatewayBackend（或 Model）和待测 Policy，通过 HTTPSource 发真实请求。当前仅完成离线与本地 mock 校验，**未进行 Kubernetes 端到端验收**。

## 独立场景

| 目录 | 自动用例 | 验证边界 |
|---|---|---|
| [retry](<retry/README.md>) | 503 后成功、耗尽、非重试状态码、precondition=false | gateway retry 与客户端 repeat 分开 |
| [tls](<tls/README.md>) | 显式跳过信任验证成功、严格模式拒绝未知 CA | 后端 TLS；尚未覆盖受信 CA/SAN、mTLS、前端 TLS |
| [auth](<auth/README.md>) | API key 有效/缺失/错误、backend auth 注入 | 合成测试值；未覆盖 JWT/Basic/OAuth |
| [session-affinity](<session-affinity/README.md>) | 两个 session 各重复 8 次，同 session provider 不变 | 同一优先级两个逻辑 provider；不同 session 不保证不同 provider |
| [prompt-guard](<ai/prompt-guard/README.md>) | regex Reject 命中/未命中 | 请求 guard；非流式，无外部 Guardrails 依赖 |
| [prompt-caching](<ai/prompt-caching/README.md>) | 自动插入缓存标记、客户端已有标记优先 | 本地 Anthropic mock 验证上游标记，不证明真实缓存命中/计费收益 |
| [model](<model/README.md>) | 精确 model 匹配、model transformation | 从 mock message content 核对上游实际 model |

## 必须先准备的环境

1. 已安装 nettest-operator、Gateway API CRD、与工作区版本兼容的 agentgateway CRD/controller/dataplane。
2. 管理 namespace `network-tests` 已有连接 Secret `target-kubeconfig`（key=kubeconfig）。默认目标与执行器同一个测试集群；不要向执行器挂载 kubeconfig。执行器镜像由 operator 配置。
3. 修改[共享目标](<base/target.yaml>)中 `spec.namespace.name`，使用**预装 Route 所在 namespace**，保持 `mode: Existing`。Policy targetRefs 是本 namespace 引用，不能填另一个 namespace。此 namespace 不被测试创建或删除。
4. 按各目录说明，事先将对应 Route rule 接到测试 Backend，或 Model wildcard `*`。**只新建 Backend 而不接 Route 不会产生有效数据路径**。示例不替你修改现有 Route；操作前先确认这些是获准使用的测试 Route，不能接管生产流量。retry/auth 还需在各自 patch 中替换 `replace-*-route`。
5. 修改[共享目标](<base/target.yaml>)的 `outputs.gatewayURL.expression` 为真实可达入口（CEL 字符串，无尾部 `/`）。每个[场景 source](<retry/source.yaml>)声明其请求路径；域名/Host/path 匹配应与既有 Route 一致。必要时设置 Host header 或调整 URL，不关闭 HTTPS 默认校验。
6. 确认 Python 镜像可拉取；TLS 还需事先验证其 OpenSSL initContainer 镜像。网络策略须允许 gateway→mock、source→gateway。controller 必须发现该 namespace。

**各目录在同一目标 namespace 互斥执行**：共享 mock 对象名和 selector 固定，不能并发，也不能复用他人的同名资源。远端资源按 UID/ledger 校验所有权，遇同名资源应停止，不强删或接管。

## 离线检查

在 `nettest-operator` 根目录执行：

```bash
kubectl kustomize example/agentgateway/retry
# 可替换为 tls/auth/session-affinity/ai/prompt-guard/ai/prompt-caching/model
go test ./example/agentgateway -v
go build ./...
go test ./...
```

[统一 Go 校验](<validate_test.go>)遍历所有目录，验证渲染、nettest CRD schema、未知字段、CRD CEL 校验规则、资源 DAG、readiness/outputs/request CEL 和网络失败不能通过拒绝用例。离线检查仅依赖本仓库与 kubectl，不读取相邻项目或访问 API server；agentgateway 资源的 schema 与兼容性需在目标集群验收。离线断言使用合成响应，不能证明 dataplane 实际行为。mock 的本地协议回归由[Python 检查](<base/mock_test.py>)覆盖：

```bash
python3 -B example/agentgateway/base/mock_test.py
```

仓库 lint 配置依赖自定义 logcheck 插件；未安装插件的标准 golangci-lint 无法运行该检查。

## 执行、复测与清理

```bash
export KUBECONFIG=/path/to/management.kubeconfig
kubectl config current-context
kubectl apply -k example/agentgateway/retry
kubectl -n network-tests wait --for=condition=Ready testtarget/agw-retry --timeout=10m
kubectl -n network-tests get testtarget agw-retry -o yaml
kubectl -n network-tests get httpsource agw-retry -o yaml
```

替换 scenario 和 CR 名；各目录名见渲染结果。HTTPSource 会在 target Ready 后自动派发；Backend Accepted/Policy Attached 不等于 dataplane ACK，也不保证 EndpointSlice 已就绪。若首轮因配置传播失败，先核对既有 Route 的 Accepted/ResolvedRefs、mock Ready Endpoint 和 gateway 状态，再等待在飞轮次结束后更新 `spec.runToken`。**原始失败须保留，不以重跑掩盖传播问题**。retry case 的 request-id 计数驻留 mock 内存，重跑前为每个 case 换新 id，或完整清理重建；不能复用奇偶计数当作新轮次证据。

验收检查最新 `status.history` 的 runID、每个 case 的 phase/statusCounts、目标 UID 与输出、远端 Job/Pod 终态及必要的 gateway 脱敏日志。TLS 严格拒绝的 502 需有证书验证错误证据；连接超时/通用 5xx 不能自行归因。PromptCaching 只核验请求标记，不把 mock usage 当作真实缓存收益。

```bash
kubectl -n network-tests delete httpsource agw-retry --timeout=10m
kubectl -n network-tests delete testtarget agw-retry --timeout=10m
kubectl -n network-tests delete configmap agw-mock-script
```

先保存脱敏结果；source 清理完成后才删 target，检查本轮创建的远端对象确已消失，再切换目录。管理侧 `agw-mock-script` 是 Kustomize 生成的脚本载体，可在本轮独占且无人使用时删除。保留已有 namespace/Gateway/Route/连接 Secret，不删 CRD、不移除 finalizer。若准备测试时手动改了 Route，应按预先记录恢复并验证，示例不会自动回滚既有对象。
