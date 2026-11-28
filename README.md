# modelserve-operator

[![Lint](https://github.com/zhexizx/modelserve-operator/actions/workflows/lint.yml/badge.svg?branch=main)](https://github.com/zhexizx/modelserve-operator/actions/workflows/lint.yml)
[![Tests](https://github.com/zhexizx/modelserve-operator/actions/workflows/test.yml/badge.svg?branch=main)](https://github.com/zhexizx/modelserve-operator/actions/workflows/test.yml)
[![E2E Tests](https://github.com/zhexizx/modelserve-operator/actions/workflows/test-e2e.yml/badge.svg?branch=main)](https://github.com/zhexizx/modelserve-operator/actions/workflows/test-e2e.yml)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

基于 Kubebuilder 编写的 Kubernetes Operator，用于声明式部署模型推理服务，并支持按副本比例的金丝雀发布（精简版 KServe），可在单机 kind 上一键运行。**默认使用内置的 mock 模型服务（`cmd/model-server`）做审核推理演示**，不涉及 GPU 调度或真实推理框架（见[局限与 Roadmap](#局限与-roadmap)）。

- 声明一个 `ModelDeployment`（`serving.zhexi.dev/v1alpha1`，短名 `md`），Operator 自动创建并维护 `<name>-stable`、`<name>-canary` 两个 Deployment 和一个共享 Service。
- 模型文件由 `busybox` initContainer 下载到 `emptyDir` 共享卷，主容器只读共享卷，Operator 与模型内部格式解耦。
- Status 维护 `observedGeneration`、`stableReadyReplicas`、`canaryReadyReplicas` 以及 `Ready` / `Progressing` / `Degraded` 三个 condition；`kubectl get md` 直接展示关键状态列。
- 所有子资源均设置 Controller `OwnerReference` 并在 controller 中通过 `Owns()` 监听：子资源被误删或手工改动会自动纠正，删除 `ModelDeployment` 时由 Kubernetes GC 级联清理。

## 主要结果

| 验证项 | 结果 | 证据 |
|---|---|---|
| 80/20 金丝雀分流 | `replicas=5, weight=20` 时生成 stable 4 + canary 1，共享 Service 挂 5 个 Ready 端点；发送 100 次 `"好评返现"`，v1 返回 `approve`、v2 返回 `reject`，`fail=0`，v2 占比落在预期区间 | `test/e2e/e2e_test.go`（CI 每次运行）、`scripts/demo.sh` |
| 权重调整与回滚 | `weight 20 → 60`（2/3）与删除 `spec.canary`（`-canary` 被主动删除、stable 扩回 5 且重新 `Ready=True`）均在 kind 与 envtest 验证通过 | `test/e2e/e2e_test.go`、`internal/controller/modeldeployment_controller_test.go` |
| 乐观锁 Conflict 稳定性 | `weight 20 ↔ 60` 连续切换 4 轮，触发 12 次 Conflict，均跳过写 status 并由框架退避重试；40 条状态变更记录里 0 次闪 `0/0`、0 次闪 `Degraded=True` | `internal/controller/modeldeployment_controller.go`、`readiness_test.go` |
| 单元测试 + envtest | 纯函数单测 + 25 个 envtest 用例（含 10 组 CRD schema 非法值、6 组边界值），controller 语句覆盖率 **89.8%**；通过 `go test -overlay` 注入 9 种常见实现错误，全部被用例抓出 | `internal/controller/*_test.go`、`.github/workflows/test.yml` |
| RBAC 反向验证 | 临时移除 `services` 的 `+kubebuilder:rbac` marker 并重新生成 RBAC 后，`make test-e2e` 在用例 1 按预期失败，controller 日志抓出 `services is forbidden` | `internal/controller/modeldeployment_controller.go`、`docs/troubleshooting.md` |
| 级联删除 | 删除 `ModelDeployment` 后，stable Deployment、canary Deployment、Service 及关联 ReplicaSet/Pod 全部被 GC 回收，无孤儿资源 | `test/e2e/e2e_test.go` 用例 5 |

## 架构

```text
kubectl apply ModelDeployment (serving.zhexi.dev/v1alpha1)
            │
            ▼
   ModelServe Operator (Reconcile + Owns)
      ├── Deployment  <name>-stable   ← replicas × (100 - weight)%
      │     └── Pod: initContainer(busybox wget modelURI → emptyDir) + server
      ├── Deployment  <name>-canary   ← replicas × weight%  (canary == nil 时主动删除)
      │     └── Pod: initContainer(busybox wget canary.modelURI → emptyDir) + server
      └── Service     <name> (80 → http)
            └── selector 仅匹配 app.kubernetes.io/instance=<name>，同时选中两组 Pod 按副本比例分流
```

声明示例（[`config/samples/serving_v1alpha1_modeldeployment.yaml`](config/samples/serving_v1alpha1_modeldeployment.yaml)）：

```yaml
apiVersion: serving.zhexi.dev/v1alpha1
kind: ModelDeployment
metadata:
  name: review-moderator
spec:
  image: model-server:v1
  modelURI: https://raw.githubusercontent.com/zhexizx/modelserve-operator/main/models/keywords-v1.txt
  replicas: 5
  canary:
    image: model-server:v1
    modelURI: https://raw.githubusercontent.com/zhexizx/modelserve-operator/main/models/keywords-v2.txt
    weight: 20
```

就绪后的查看效果：

```text
$ kubectl get md -n demo
NAME               READY   WEIGHT   STABLE   CANARY   AGE
review-moderator   True    20       4        1        24s
```

`cmd/model-server` 提供 `POST /predict {"text": "..."}` 和 `GET /healthz`。词表 [`models/keywords-v1.txt`](models/keywords-v1.txt) 不含“返现”（返回 `approve` / `v1`），[`models/keywords-v2.txt`](models/keywords-v2.txt) 新增了“返现”（返回 `reject` / `v2`），因此用同一条 `"好评返现"` 即可直观观察灰度分流效果。

## 运行

依赖：Docker、kind、kubectl、Go 1.26。本地在 WSL2 + Docker Desktop 上验证，CI 跑在 GitHub Actions Ubuntu runner 上。

### 一键体验（独立 kind 集群）

```bash
make kind-demo          # 新建独立集群 modelserve-demo，构建加载镜像、部署 operator、跑 100 次分流测试
make kind-demo-clean    # 删除演示集群 modelserve-demo
```

演示集群跑起来后，可以继续体验灰度放量、回滚和级联删除：

```bash
# 1. 把金丝雀权重从 20 调到 60（stable 4→2，canary 1→3）
kubectl patch md review-moderator -n demo --type=merge -p '{"spec":{"canary":{"weight":60}}}'
kubectl get md -n demo -w

# 2. 移除 canary 段回滚（主动删除 review-moderator-canary，stable 扩回 5）
kubectl patch md review-moderator -n demo --type=merge -p '{"spec":{"canary":null}}'

# 3. 删除 ModelDeployment，观察子资源被级联清理
kubectl delete md review-moderator -n demo
kubectl get deploy,svc -n demo
```

### 本地开发与测试

```bash
make test               # 生成 manifests/deepcopy + fmt + vet + 单测与 envtest（不需要 kind）
make lint               # golangci-lint（含 Kubernetes logcheck 插件）
make test-e2e           # 新建独立 kind 集群跑完整 7 个 e2e 用例，通过后自动清理集群
make run                # 在本地运行 controller，连接当前 kubeconfig 上下文（先确保集群内未同时跑 controller）
```

> **WSL2 / 本机代理提示**：如果终端里设置了回环代理（如 `HTTP_PROXY=http://127.0.0.1:12450`），`kind create` 会把该代理带进节点容器导致拉取公网镜像失败（见 [`docs/troubleshooting.md`](docs/troubleshooting.md) 第 8 条）。`make kind-demo` 已自动处理该情况；跑 `make test-e2e` 时可在命令前清空代理变量：
> `http_proxy= https_proxy= HTTP_PROXY= HTTPS_PROXY= all_proxy= ALL_PROXY= make test-e2e`

## 测试和 CI

| 层级 | 覆盖内容 | 文件 |
|---|---|---|
| 纯函数单元测试 | `splitReplicas` 边界与夹紧、`podTemplateFor` 模板与 env/resources 透传、`deploymentReady` 滚动升级判定、`setStatusConditions` 互斥与状态反转、`applyStatus` 出错保留 ready 数 | `internal/controller/*_test.go` |
| envtest 集成测试（25 个用例） | 默认值、Reconcile 幂等性（generation 不变）、selector/label、OwnerReference、weight 20→60→删 canary、镜像更新、Service/副本自愈、status 流转；10 组非法 schema 与 6 组边界值 | `modeldeployment_controller_test.go`、`modeldeployment_validation_test.go` |
| kind e2e 测试（7 个用例） | controller 运行与 metrics 接口；创建 sample（4/1 + 5 个 Ready EndpointSlice 端点）；100 次真实请求分流验证（`approve+v1` / `reject+v2`）；patch weight 20→60；删除 `spec.canary`；删除 MD 级联清理 | `test/e2e/e2e_test.go`、`test/e2e/e2e_suite_test.go` |

GitHub Actions 在每次 push / PR 自动执行三个 workflow：
- **Lint**（`.github/workflows/lint.yml`）：`make lint-config` + `make lint`
- **Tests**（`.github/workflows/test.yml`）：`go mod tidy` + `make test`（单测 + envtest）
- **E2E Tests**（`.github/workflows/test-e2e.yml`）：安装固定版本 `kind v0.33.0`，执行 `make test-e2e`（跳过 cert-manager，自动构建并加载 operator 与 `model-server:v1` 镜像）

## 设计

**代码组织**
- 核心决策逻辑全部拆成无副作用纯函数（`replicas.go`、`podtemplate.go`、`readiness.go`），用普通 `go test` 快速验证；reconciler 方法（`deployment.go`、`service.go`、`modeldeployment_controller.go`）只负责调用纯函数并与 API server 交互。
- Condition 类型与 Reason 常量导出在 `api/v1alpha1/conditions.go`，供 controller 与测试共享。

**API 与 CRD**
- `spec.env` 直接复用原生 `[]corev1.EnvVar`、`spec.resources` 复用 `corev1.ResourceRequirements`：使用者无需学习新字段，天然支持 `secretKeyRef` / `configMapKeyRef`。
- `status` 只放观测到的事实（`conditions`、`observedGeneration`、`stableReadyReplicas`、`canaryReadyReplicas`），不重复存放期望值（如 `weight`）；`kubectl get md` 的 `WEIGHT` 列直接从 `.spec.canary.weight` 取值。
- `observedGeneration` 用来标明 status 对应的是哪一版 spec：只有 `status.observedGeneration == metadata.generation` 时，`Ready=True` 才代表当前 spec 已经生效。

**副本拆分与金丝雀**
- 不引入 Istio / Gateway API，而是让 stable 和 canary 两个 Deployment 共用一个 Service（Service 的 selector 只匹配 `app.kubernetes.io/instance`，Deployment selector 额外带 `serving.zhexi.dev/track` 防止两个 ReplicaSet 互抢 Pod）。好处是 kind 上零外部依赖、易复现。
- `splitReplicas`：`canary == nil` 或 `weight == 0` 全给 stable；`weight == 100` 全给 canary；其余按四舍五入 `(total*weight + 50) / 100` 计算，且当 `total >= 2` 且 `0 < weight < 100` 时夹在 `[1, total-1]` 之间，避免小权重时 canary 算成 0 导致灰度未生效。
- `spec.canary == nil` 时主动删除 `<name>-canary`；`weight == 0` 时保留 0 副本的 canary Deployment（方便预留配置或随时恢复）。

**Reconcile 与 Status 状态机**
- `CreateOrUpdate` 的 mutate 函数只修改自有字段（例如 Service 只改 `Selector` 和 `Ports`，不整体覆盖 `Spec`，避免清空 `ClusterIP`）。
- 三个 condition 每次 reconcile 都全部写一遍（`meta.SetStatusCondition` 不会自动清除未传入的 condition）：出错时 `Degraded=True`（其余 False）；全部完成时 `Ready=True`（其余 False）；进行中时 `Progressing=True`（其余 False）。`Ready` 与 `Progressing` 互斥。
- `deploymentReady` 参考 `kubectl rollout status`，同时检查 `ObservedGeneration >= Generation` 以及 `UpdatedReplicas`、`AvailableReplicas`、`Replicas` 均等于目标副本数，避免滚动更新初期旧 Pod 仍 Ready 造成误报。
- 遇到 `409 Conflict` 直接返回错误重试而不写 status；遇到其他错误时写 `Degraded=True`、更新 `observedGeneration`，但保留上次的 ready 副本数，并用 `errors.Join(reconcileErr, statusErr)` 防止 status 更新结果覆盖原始 reconcile 错误。

**模型加载解耦**
- initContainer 下载 `modelURI` 到 `emptyDir` 的 `/models/model.txt`，主容器通过 `MODEL_PATH` 环境变量读取；端口统一命名为 `http`，`readinessProbe` 和 Service `targetPort` 均按端口名引用。换成 ONNX / LLM 等真实模型服务镜像时，Operator 代码无需修改。

## 局限与 Roadmap

- **按副本比例分流的精度限制**：流量粒度受总副本数约束（例如 5 副本最小粒度 20%），且 Kubernetes Service 是连接级负载均衡，实际比例存在统计波动；更精细的分流需要接入 Gateway API / Istio。
- **`PodTemplateSpec` 覆写导致的额外 Update**：当前 `dep.Spec.Template = podTemplateFor(...)` 会清空 API server 填补的默认值，使 `CreateOrUpdate` 每次都触发 Update（不引发滚动发布，但会增加 Conflict 机会）。计划改为 **Server-Side Apply** 根治。
- **initContainer 镜像硬编码**：当前固定使用 `busybox:1.36` 且默认从 GitHub raw 下载模型文件；弱网或离线环境受限。计划参考 KServe 改为通过启动参数或 ConfigMap 可配置。
- **未监控底层滚动超时**：当前 `Degraded` 只反映 reconcile 报错，尚未汇总底层 Deployment 的 `ProgressDeadlineExceeded`（如镜像拉取失败或 Pod 持续 CrashLoopBackOff）。
- **其他 Roadmap**：Validating Webhook（跨字段校验）、自动扩缩容（含缩容到 0）、GPU 资源支持、基于指标的自动推进与回滚、`cmd/model-server` 的 OpenAI 兼容 LLM 后端。

## 文档

- [`docs/troubleshooting.md`](docs/troubleshooting.md)：开发与测试过程中遇到的 10 个典型问题、根因与预防措施。
- [`config/samples/serving_v1alpha1_modeldeployment.yaml`](config/samples/serving_v1alpha1_modeldeployment.yaml)：完整示例 CR。
- [`hack/`](hack/)：前期手工部署 Pod / 金丝雀 / CRD 草稿的演进记录。
