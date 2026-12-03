# nettest-operator

## 项目介绍

[nettest-operator](https://github.com/yylt/nettest-operator) 是 Kubernetes 网络测试 Operator：从 Secret 读取 kubeconfig，在被测集群准备资源，在执行集群启动 Job，发送真实 HTTP/HTTPS 请求并使用 CEL 断言结果。管理、被测、执行集群可以是同一个集群；真正跨集群的链路仍待验收。

| CR | 职责 |
|---|---|
| `TestTarget` | 创建被测资源、观察就绪状态并导出 `status.outputs`，也可仅声明已有地址。 |
| `HTTPSource` | 配置执行环境和用例，启动执行器 Job，将每轮汇总写入 `status.history`。 |

两者均为 namespace 级资源，API 为 `nettest.io/v1alpha1`。`HTTPSource.spec.test.targetRef` 引用同 namespace 的 `TestTarget`，其 outputs 可绑定到请求参数。

| 入口 | 本地产物 | 默认镜像仓库 |
|---|---|---|
| [operator](<cmd/operator/main.go>) | `bin/manager` | `ghcr.io/yylt/nettest-operator` |
| [http-executor](<cmd/http-executor/main.go>) | `bin/http-executor` | `ghcr.io/yylt/nettest-http-executor` |

执行器不导入 API 包或 client-go，也不挂载 operator 的 kubeconfig；Job 容器名固定为 `executor`，配置路径固定为 `/etc/nettest/run.json`。Job 模板允许 ServiceAccount、hostNetwork、卷和 init containers，并非完整安全沙箱；运行配置使用 ConfigMap，不应嵌入生产凭据。

### 语义与边界

- **不可变**：整个 `TestTarget.spec` 和 `HTTPSource.spec.environment` 由 reconcile 中的摘要校验保护。没有 admission webhook，修改虽可写入 CR，却不会被接受执行。
- **不接管、不修复漂移**：目标资源丢失报 `Missing`，修改报 `Modified`，不会重建或还原。所有权通过 ledger 和 UID 校验；创建的 namespace 还需匹配管理标记。ledger 丢失时拒绝盲目重建，UID 不符时禁止删除。
- **Failed 不等于 Error**：网络请求失败对应断言 **Failed**；表达式本身错误才是 **Error**。
- **结果仅从终态 Pod 日志读取一次**：校验 `executor` 日志中的 run id、source UID、摘要和序号；缺失、截断或校验失败时拒绝结果，不伪造空结果。
- **请求路径固定**：`connectTo` 对整个请求生命周期（包括重定向）固定拨号目标，跨域跳转丢弃自定义 header；默认校验证书。
- **超限报错**：限额以 [limits.go](<internal/limits/limits.go>) 为准，不静默截断后继续断言。

## 快速入门

### 前置条件

准备 Go（版本以 [go.mod](<go.mod>) 为准，当前为 1.26.0）、Docker、kubectl，以及明确的管理/被测/执行集群访问权限。Makefile 缺失的生成和部署工具会下载到 `bin/`。两个镜像需先实际构建并发布到可访问的仓库；下列 `latest` 是默认标签，不代表已存在的发布版本，正式使用应固定已验证版本。

```bash
git clone https://github.com/yylt/nettest-operator.git
cd nettest-operator

# 本机构建和推送两个单架构镜像；需先登录有推送权限的仓库。
export IMG=ghcr.io/yylt/nettest-operator:latest
export IMG_HTTP_EXECUTOR=ghcr.io/yylt/nettest-http-executor:latest
make docker-build docker-push IMG="$IMG"
make docker-build-http-executor docker-push-http-executor IMG_HTTP_EXECUTOR="$IMG_HTTP_EXECUTOR"

# 仅在确认的管理集群部署。
export KUBECONFIG=/path/to/management.kubeconfig
kubectl config current-context
make deploy IMG="$IMG" IMG_HTTP_EXECUTOR="$IMG_HTTP_EXECUTOR"
kubectl -n nettest-operator-system rollout status deployment/nettest-operator-controller-manager

kubectl create namespace network-tests
kubectl -n network-tests create secret generic target-kubeconfig \
  --from-file=kubeconfig=/path/to/target.kubeconfig
kubectl -n network-tests create secret generic source-kubeconfig \
  --from-file=kubeconfig=/path/to/source.kubeconfig
```

`make deploy` 安装 CRD、RBAC 与 manager，替换执行器镜像占位符，并修改本地 [manager kustomization](<config/manager/kustomization.yaml>)，执行后检查 diff。执行器镜像必须可被**执行集群**拉取；直接运行 manager 时仍需显式传入 `--executor-image`，不能依赖源码中的旧默认值。

先编辑 [静态目标](<config/samples/target-static.yaml>)：把 `baseURL` 改为从执行环境可达的真实地址，确认 `Existing` namespace 已在被测集群存在。核对 [静态来源](<config/samples/source-static.yaml>) 的 Secret 引用和 namespace；其 `targetRef: static-vip` 与静态目标配套，不能直接替换成输出字段不同的 NodePort 示例。`Create` 模式 namespace 必须尚不存在，使用最小权限 kubeconfig。

```bash
kubectl apply -f config/samples/target-static.yaml
kubectl -n network-tests wait --for=condition=Ready testtarget/static-vip --timeout=5m
kubectl -n network-tests get testtarget static-vip -o yaml
kubectl apply -f config/samples/source-static.yaml
kubectl -n network-tests get httpsource static-vip-probe -o yaml
```

验收应同时核对 CR Conditions、目标 outputs、执行集群 Job/Pod 的终态与日志、`status.history`，不能只看 manager 启动成功。清理按 CR 生命周期执行，等待 finalizer 完成远端资源清理，不要直接删除 CRD 代替清理。

### 镜像构建

```bash
# 单架构始终使用 docker build；不指定时使用 Docker 默认平台。
make docker-build GOARCH=arm64
make docker-build-http-executor PLATFORM=linux/amd64

# 多架构：使用已配置好的 buildx builder，并推送两个镜像。
make docker-buildx IMG="$IMG" IMG_HTTP_EXECUTOR="$IMG_HTTP_EXECUTOR"
# 可覆盖默认 linux/amd64,linux/arm64：PLATFORMS=linux/amd64
```

两个 Dockerfile 已消费 `TARGETOS` / `TARGETARCH`。由于构建阶段未固定到宿主平台，跨架构构建还需要 builder 提供对应原生节点或 QEMU；Makefile 不负责创建/删除 builder。GitHub Actions 镜像工作流在 `v*` tag 或手动运行时发布两个多架构镜像，手动发布需指定合法 Docker tag；它不在 PR 上发布镜像。

## Kubernetes 兼容性

目前**没有经版本矩阵验证的最低 Kubernetes server 版本**，不以 Go 依赖版本推导服务器兼容范围。已有记录只完成同集群验证，且未记录可作为支持承诺的版本矩阵。

| 范围 | 实际使用的能力与验收要求 |
|---|---|
| 管理集群 | [CRD](<config/crd/bases/nettest.io_testtargets.yaml>) 使用 `apiextensions.k8s.io/v1`；部署使用 `apps/v1`、`rbac.authorization.k8s.io/v1` 和 core/v1。须实际验证 CRD schema、status 子资源、RBAC 及 manager reconcile。 |
| 被测集群 | 需要所选 manifest 对应的 API/CRD、资源权限及 namespace 策略；自定义资源和网关 API 必须预先安装，不能只因 operator 可启动就视为兼容。 |
| 执行集群 | [执行器 Job](<internal/source/job.go>) 使用 `batch/v1` Job 与 core/v1 Pod/ConfigMap，并读取 Pod 日志；需验证镜像拉取、调度、终态和结果回收。 |
| 网络与示例 | CNI、NodePort、VIP/FIP 路由、DNS、TLS、NetworkPolicy 等取决于现场配置；[网络矩阵模板](<example/net-matrix/README.md>) 尚未真实集群验收，不构成支持声明。 |

fake client、httptest 和离线 CRD 校验不能替代 API server 接受 CRD、完整 reconcile 或跨集群测试。发布前应分别记录管理/被测/执行集群的 Kubernetes 版本、CNI 与实际场景结果。

## 开发路线

- 现有能力：双 CR、资源依赖和输出绑定、HTTP/HTTPS 请求、CEL 断言、终态日志校验与有限历史保留。
- 待完善：source 侧完整快照/排队语义。当前仍有 `TODO(step4)`，仅在没有在飞轮次且配置摘要变化时派发新 Job，不承诺完整队列行为。
- 待验收：真正跨集群链路、Kubernetes 版本矩阵及网络矩阵现场场景。

```bash
# 非生成式检查（CI 也直接运行这些命令）
go test ./...
go vet ./...
go build ./...

# 修改 API 类型或 markers 后才重新生成，并审查 diff
make manifests generate
# 下列目标包含生成、格式化等副作用
make build
make test
```

测试使用 fake client、httptest 及离线 YAML/CRD 校验，没有 envtest；网络矩阵测试还需要本机 kubectl（仅用其 Kustomize 离线渲染）。现有 `test-e2e` 是缺少对应测试目录的脚手架，不是可用验收目标。

## 参考文档

- [项目仓库](https://github.com/yylt/nettest-operator)、[Kubernetes Operator 模式](https://kubernetes.io/docs/concepts/extend-kubernetes/operator/)、[Kubebuilder 文档](https://book.kubebuilder.io/)。
- API：[TestTarget](<api/v1alpha1/testtarget_types.go>)、[HTTPSource](<api/v1alpha1/httpsource_types.go>)。
- 示例：[静态目标](<config/samples/target-static.yaml>)、[动态 NodePort 目标](<config/samples/target-nodeport.yaml>)、[网络矩阵](<example/net-matrix/README.md>)。
- [Apache-2.0 许可证](https://www.apache.org/licenses/LICENSE-2.0)。

## 联系我们

通过 [GitHub Issues](https://github.com/yylt/nettest-operator/issues) 报告问题或提出建议。请提供脱敏的版本、环境、复现步骤、Conditions 与错误信息，不上传 kubeconfig、Token、私钥或真实 Secret。

## 贡献者

感谢所有贡献者，参见 [贡献记录](https://github.com/yylt/nettest-operator/graphs/contributors)。欢迎提交最小范围的 PR，附验证结果和已知边界，并遵守 [AGENTS.md](<AGENTS.md>)。
