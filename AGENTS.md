# nettest-operator 智能体指南

## 项目概览（Project overview）

本项目是独立的 Go Kubernetes 网络测试 Operator：从 Secret 读取 kubeconfig，在指定集群创建被测资源，再在执行集群启动 Job，发送真实 HTTP/HTTPS 请求并断言结果

- API：`nettest.io/v1alpha1`，包含 namespace 级 `TestTarget` 和 `HTTPSource`；二者通过同 namespace 的 `targetRef` 关联。
- `TestTarget`：准备被测资源、观察就绪状态、导出 `status.outputs`。
- `HTTPSource`：配置执行环境与用例，启动执行器 Job，将结果写入 `status.history`。

| 位置 | 职责 |
|---|---|
| `cmd/operator` | manager 入口，产物 `bin/manager` |
| `cmd/http-executor` | Job 内执行器，产物 `bin/http-executor` |
| `api/v1alpha1` | API 类型与 Kubebuilder markers |
| `internal/controller` | 两类 CR 的 reconcile 流程 |
| `internal/plan`、`internal/provision`、`internal/remote` | 资源依赖图、远端操作、客户端池与所有权 ledger |
| `internal/source` | 运行配置、Job 构造与结果解析 |
| `internal/httpexec`、`internal/cel` | HTTP 请求、CEL 断言 |
| `internal/protocol`、`internal/limits`、`internal/cond` | 执行协议、限额、Condition 与摘要辅助函数 |
| `config` | CRD、RBAC、部署配置与示例 |
| `Dockerfile`、`Dockerfile.http-executor` | manager 与执行器镜像 |

执行器容器名固定为 `executor`，配置路径固定为 `/etc/nettest/run.json`。

## 构建与测试命令（Build and test commands）

以下命令均在本仓库根目录执行。Go 版本以 `go.mod` 为准，当前为 Go 1.26.0；辅助工具版本由 Makefile 固定，缺失时会下载到 `bin/`。

```bash
# 不生成文件的基本构建与单元测试
go build ./...
go test ./...

# 生成 CRD/RBAC 与 DeepCopy；修改 API 类型或 markers 后执行
make manifests generate

# 生成、格式化、vet，并构建两个二进制
make build

# 生成、格式化、vet，并运行单元测试，输出 cover.out
make test

# 代码检查；自动修复后检查 diff，避免夹带无关修改
make lint
make lint-fix

# 本机启动 manager，会访问当前 kubeconfig 指定的集群
make run
```

`make build`、`make test` 和 `make run` 均有生成或格式化副作用，执行后检查工作区差异。仅修改文档时核对内容、命令及 diff，无需运行 Go 测试。

## 代码风格指南（Code style guidelines）

- 保持现有目录与包边界，只修改任务相关内容，优先使用标准库与已有辅助函数。
- 使用 gofmt/goimports，遵循 `.golangci.yml`；排序使用 `slices`，避免引入被 depguard 禁止的 `sort` 包。
- API 遵循 Kubernetes 命名约定，状态使用 `metav1.Condition`，时间使用 `metav1.Time`。
- reconcile 必须幂等；更新前读取最新对象，正确处理冲突；管理集群内适用的从属资源使用 owner reference，远端资源按 ledger 与 UID 校验所有权。
- 使用结构化日志：消息首字母大写、末尾不加句号，明确对象类型，键值成对；不要输出敏感字段。
- 不手改 `config/crd/bases/*.yaml`、`config/rbac/role.yaml` 或 `zz_generated.*.go`，修改来源后用生成命令更新；`PROJECT` 由 Kubebuilder 管理。
- 保留 `+kubebuilder:scaffold:*` 标记；新增 API 或 webhook 脚手架使用 Kubebuilder CLI。当前项目为单 API group，未启用 webhook。

## 测试说明（Testing instructions）

- 测试使用标准 `go test`、fake client、`httptest` 和离线 YAML/CRD 校验。新增行为应在对应包边界增加测试，覆盖失败分支与限额边界。
- 当前不使用 envtest：原有测试资产下载受网络限制。不要恢复依赖 envtest 的 `suite_test.go`，不要让 `make test` 依赖 `setup-envtest`。
- 修改 Go 代码后执行格式与 lint 检查、`go build ./...` 和 `go test ./...`；使用 `make build` / `make test` 时注意其生成副作用。
- 修改 API 类型或 markers 后执行 `make manifests generate`，审查生成的 CRD、RBAC 与 DeepCopy 差异。
- 完整 reconcile、CRD 被 API server 接受以及真正跨集群的行为需要集群验收。有明确测试 kubeconfig/context 与测试范围时执行；环境缺失时在结果中注明未验证项，不声称已通过。
- 当前 source 调度仍有 `TODO(step4)`：没有在飞轮次且配置摘要变化时才派发新 Job；不要将其描述为已实现完整快照/排队语义。已有文档记录仅完成同集群验证，真正跨集群仍待验收。
- Makefile 保留了 `test-e2e` 脚手架目标，但当前仓库没有对应 `test/e2e` 测试；不要把该目标列为有效验收，也不要为文档补齐它而创建或删除 Kind 集群。

必须保持以下语义：

1. `TestTarget.spec` 与 `HTTPSource.spec.environment` 由 reconcile 中的摘要校验保护为不可变；没有 admission webhook。
2. 所有权依据 ledger 和 UID 校验，namespace 还需匹配管理标记；不接管、不修复漂移、不重建被删除资源，UID 不符时禁止删除。
3. 网络请求失败对应断言 **Failed**；表达式错误对应 **Error**，不能混淆。
4. 结果只从终态 Pod 的 `executor` 日志读取一次，验证 run id、source UID、摘要与序号；日志缺失、截断或校验失败时不得伪造结果。
5. 超限输入或结果应明确报错，不得截断后继续断言；历史保留与诊断消息缩减遵循已有实现。

## 安全注意事项（Security considerations）

- kubeconfig、Token、证书私钥及真实 Secret 不得提交，也不得写入日志、状态、示例或测试快照；示例使用占位符。`.gitignore` 仅忽略 `*.kubeconfig`，其他文件名仍需自行检查。
- 执行器不得导入 `api/` 或引入 client-go；项目内依赖限于 `internal/{protocol,limits,cel,httpexec}`。不要向执行器传递或挂载 operator 的 kubeconfig。可用 `go list -deps ./cmd/http-executor` 检查传递依赖。
- 远端 kubeconfig 使用满足测试需求的最小权限；新增资源操作时同步审查 RBAC markers 与生成结果，避免扩大权限。
- 被测地址、响应与表达式均按不可信输入处理，保留 HTTP 大小、超时、重定向与执行限额。
- `connectTo` 必须在整个请求生命周期（含重定向）固定拨号目标；跨域重定向丢弃自定义 header，不使用环境代理改变测试路径，不引入可能重放请求的自动重试。
- 默认校验证书；`insecureSkipVerify` 仅允许用例显式启用，不得改成全局默认。
- Job 模板允许配置 ServiceAccount、hostNetwork、卷与 init containers，不能把执行器描述为完整安全沙箱；运行配置使用 ConfigMap，避免在用例中嵌入生产凭据。

## 额外说明（Add extra instructions）

### 提交与变更范围
提交说明应简洁描述实际变更与验证情况；未获明确指示不主动提交，远程推送由用户执行。
不要回退或覆盖用户已有改动。

### 大型数据与测试产物

使用小型、可复现、脱敏的测试样例；超限测试在运行时构造数据，不将大型响应、原始集群日志、抓包或真实集群导出加入仓库。`bin/` 与 `cover.out` 是本地产物，不提交。

限额以 `internal/limits/limits.go` 为唯一代码来源；当前关键值如下，调整时同步校验逻辑、测试及相关文档：

| 项目 | 上限 |
|---|---|
| 请求体 / 单次响应体 | 各 1 MiB |
| 用例数 / 每用例重复次数 | 50 / 100 |
| 单用例聚合结果内存 | 16 MiB |
| 单条结果日志 / 总执行日志 | 64 KiB / 8 MiB |
| 序列化 status / 历史条数 | 256 KiB / 20 |
| 单请求超时 / 单轮执行超时 | 60 秒 / 1 小时 |

不要把这些限额改成静默截断或通过无限增大限额处理大数据。

### 部署步骤

部署前明确管理集群、被测集群与执行集群及各自 namespace。下列示例使用已确认的管理集群 kubeconfig；镜像地址需替换为真实仓库与版本，执行器镜像必须能被执行集群拉取。

```bash
export KUBECONFIG=/path/to/management.kubeconfig
kubectl config current-context
export IMG=registry.example.com/nettest-operator:tag
export IMG_HTTP_EXECUTOR=registry.example.com/nettest-http-executor:tag

make manifests generate
make docker-build docker-push IMG="$IMG"
make docker-build-http-executor docker-push-http-executor IMG_HTTP_EXECUTOR="$IMG_HTTP_EXECUTOR"
make deploy IMG="$IMG" IMG_HTTP_EXECUTOR="$IMG_HTTP_EXECUTOR"

kubectl -n nettest-operator-system rollout status deployment/nettest-operator-controller-manager
kubectl -n nettest-operator-system logs deployment/nettest-operator-controller-manager -c manager
```

`make deploy` 会安装 CRD、RBAC 与 manager，并替换执行器镜像占位符；同时会修改本地 `config/manager/kustomization.yaml` 中的 manager 镜像，执行后检查 diff。单独安装 CRD 可用 `make install`。

在管理集群创建测试 namespace 与目标/执行集群的 kubeconfig Secret（默认 key 为 `kubeconfig`），按环境修改 `config/samples` 中的引用、地址和用例，再应用选定示例。验收应检查 CR 的 Conditions、目标输出、执行 Job/Pod 与 `status.history`，不能只看 manager 启动成功。清理按 CR 生命周期执行，保留 finalizer 与所有权校验；不要直接删除 CRD 来代替远端资源清理。
