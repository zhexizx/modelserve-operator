# 排障与踩坑记录

整理自开发、envtest 与 kind e2e 过程中的真实问题，每条包含现象、根因与处理措施。

编号 `1`–`10` 沿用原始记录顺序以保持与 `README.md` 等交叉引用一致；下方先按场景提供速查索引。

## 问题速查索引

### 一、本地环境与演示/E2E 复现

- [#5 latest tag 导致 kind 报 ImagePullBackOff 且同 tag 重建不生效](#5-latest-tag-导致-kind-报-imagepullbackoff-且同-tag-重建不生效)：`latest` 默认触发远端拉取且同 tag 不触发滚动，改为显式版本号与 `IfNotPresent`
- [#8 make test-e2e 因 WSL 代理透传卡在 curl-metrics 拉镜像超时](#8-make-test-e2e-因-wsl-代理透传卡在-curl-metrics-拉镜像超时)：`kind` 节点容器继承宿主机 `127.0.0.1` 代理导致拉镜像失败，建集群前需清空代理变量
- [#9 e2e 集群残留重跑导致 context 错指与 ClusterRoleBinding already exists](#9-e2e-集群残留重跑导致-context-错指与-clusterrolebinding-already-exists)：复用残留集群可能误操作开发集群并残留集群级绑定，补齐 context 校验与清理

### 二、Controller 并发与状态机

- [#1 调整权重时 status 偶尔闪现 0 副本与 Degraded](#1-调整权重时-status-偶尔闪现-0-副本与-degraded)：`409 Conflict` 提前中断子资源同步却直接写回半成品 status，改为 Conflict 退避重试、普通错误保留旧副本数
- [#2 kubectl patch 后立刻 kubectl wait 瞬间通过](#2-kubectl-patch-后立刻-kubectl-wait-瞬间通过)：`kubectl wait` 不检查 `observedGeneration` 命中旧 `Ready=True`，等待逻辑改为联合校验 `generation`
- [#3 CreateOrUpdate 每次都返回 updated 而非 unchanged](#3-createorupdate-每次都返回-updated-而非-unchanged)：整体覆盖 `PodTemplateSpec` 清空 API server 默认值，计划通过 Server-Side Apply 根治
- [#6 删掉 canary 配置后实例永远停在 Progressing](#6-删掉-canary-配置后实例永远停在-progressing)：移除 `spec.canary` 时未清理 `-canary` Deployment 且未置位 `canaryDone`，补齐主动删除与完成标记

### 三、Kubebuilder 脚手架、CRD 与构建

- [#4 make run 正常但部署到集群报 services is forbidden](#4-make-run-正常但部署到集群报-services-is-forbidden)：本地与 envtest 使用管理员权限测不到 RBAC，需补齐 `+kubebuilder:rbac` marker 并由真实 Pod e2e 验证
- [#7 CRD marker 与 JSON tag 静默失效及 omitempty 陷阱](#7-crd-marker-与-json-tag-静默失效及-omitempty-陷阱)：`controller-gen` 静默跳过拼错的 marker，且 `omitempty` 省略零值 `0`，靠 diff 检查、envtest 与 JSON 反序列化防护
- [#10 Makefile 配方行误用空格导致静默跳过构建](#10-makefile-配方行误用空格导致静默跳过构建)：空格缩进使 target 退化为空规则并输出 `Nothing to be done`，统一使用 Tab 并用 `make -n` 检查

---

## 1. 调整权重时 status 偶尔闪现 0 副本与 Degraded

- **现象**：把 `canary.weight` 在 `20` 和 `60` 之间来回切换时，`kubectl get md -w` 偶尔闪现 `STABLE=0, CANARY=0, Degraded=True`，紧接着下一次 reconcile 又恢复正常。
- **根因**：`controllerutil.CreateOrUpdate` 从本地 informer cache 读取 Deployment 并提交 Update，若此时 `kube-controller-manager` 的 Deployment controller 刚好更新了同一对象，API server 会返回 `409 Conflict`。旧逻辑把它当成普通错误直接写 status——此时负责同步子资源并采集就绪状态的 `reconcileChildren` 已提前返回，用于汇总本轮副本数与完成标记的观测结构 `observation` 尚未填完，导致将 `0/0` 和 `Degraded=True` 写进了集群。
- **处理与预防**：
  - 在 `Reconcile` 中对 `apierrors.IsConflict(reconcileErr)` 单独处理：直接返回 error 交给框架退避重试，**不写 status**。
  - 其他非 Conflict 错误写 `Degraded=True` 且仍更新 `observedGeneration`，但**保留上一次的 ready 副本数**，不覆写成 `0/0`（收敛在根据观测结果计算内存 `md.Status` 的纯函数 `applyStatus` 中，并配单元测试验证）。
  - 实测：`weight 20 ↔ 60` 连续切换 4 轮，触发 12 次 Conflict，全程无一次闪烁。

## 2. kubectl patch 后立刻 kubectl wait 瞬间通过

- **现象**：修改 `spec.canary.weight` 后立刻执行 `kubectl wait --for=condition=Ready`，命令瞬间返回成功，但此时副本数仍是修改前的旧值。
- **根因**：`kubectl patch` 只递增了 `metadata.generation`，controller 尚未完成新一轮 reconcile，status 里保留的仍是上一版 spec 对应的 `Ready=True`。`kubectl wait` 本身不校验 `observedGeneration`。
- **处理与预防**：status 维护 `observedGeneration`；e2e 中等待实例就绪的 `waitReady()` 和演示脚本 `scripts/demo.sh` 在同一次 `kubectl get` 中同时读取 `metadata.generation`、`status.observedGeneration` 和 `Ready` condition，必须同时满足 `observedGeneration == generation` 且 `Ready == True` 才判定收敛完成。

## 3. CreateOrUpdate 每次都返回 updated 而非 unchanged

- **现象**：即使 `ModelDeployment` 的 spec 没有变化，Deployment 的 `CreateOrUpdate` 每次仍打印 `operation=updated`，几乎看不到 `unchanged`（一次滚动验证中出现 36 次 `updated` / 0 次 `unchanged`）。
- **根因**：`dep.Spec.Template = podTemplateFor(...)`（生成目标 `PodTemplateSpec` 的辅助函数）整体替换了整个模板结构体，清空了 API server 自动补齐的默认值（如 `TerminationGracePeriodSeconds`、`DNSPolicy`、`RestartPolicy`）；`CreateOrUpdate` 执行 `DeepEqual` 对比时认为对象发生了变更，因此每次都会发送 Update。
- **影响与后续**：API server 补回默认值后 Pod template 实际内容未变，Deployment 的 `generation` 不会增加，也不会触发无意义的滚动更新，但额外的 Update 会提高乐观锁 Conflict 的概率。根治方案是改用 Server-Side Apply（已列入 Roadmap）。

## 4. make run 正常但部署到集群报 services is forbidden

- **现象**：本地 `make run` 和 `make test`（envtest）全绿，但部署进集群后 controller 无法工作，日志持续报：
  `failed to list *v1.Service: services is forbidden: User "system:serviceaccount:modelserve-operator-system:modelserve-operator-controller-manager" cannot list resource "services"`
- **根因**：`make run` 复用本地 kubeconfig（管理员权限），envtest 同样使用管理员证书，两者都**测不到 RBAC**；而集群内运行的 controller Pod 使用受 `ClusterRole` 约束的 `ServiceAccount`。
- **处理与预防**：
  - Controller 每操作一种资源，或在注册时通过 `Owns()` 声明监听一种归属子资源，都同步补齐对应的 `+kubebuilder:rbac` marker 并执行 `make manifests`。
  - 通过 e2e（部署真实的 controller Pod）验证 RBAC，并做过反向验证：临时删除 `services` 的 RBAC marker 后，e2e 准确在用例 1 失败。

## 5. latest tag 导致 kind 报 ImagePullBackOff 且同 tag 重建不生效

- **现象**：将本地镜像打成 `:latest` 加载进 kind 后，Pod 依然报 `ImagePullBackOff`；或者改完代码沿用相同 tag 重建并 `deploy`，集群中运行的仍是旧镜像。
- **根因**：镜像 tag 为 `latest` 时，Kubernetes 默认将 `imagePullPolicy` 设为 `Always`，会尝试向远端仓库拉取仅存在于本地的镜像；而沿用相同的非 `latest` tag 时，Deployment 的 spec 字段没有变化，不会触发滚动更新。
- **处理与预防**：镜像统一使用显式版本号（如 `model-server:v1`、`modelserve-operator:v0.1.0`），并在 Pod 模板中显式设置 `ImagePullPolicy: IfNotPresent`；每次迭代发布递增版本号。

## 6. 删掉 canary 配置后实例永远停在 Progressing

- **现象**：移除 `spec.canary` 后，`-canary` Deployment 被正确删掉，stable 也扩回了全部副本，但 `ModelDeployment` 始终停留在 `Ready=False`、`Progressing=True`。
- **根因**：在 `spec.canary == nil` 分支里没有将 `obs.canaryDone`（`observation` 中表示 canary 侧是否收敛完成的布尔标记）设为 `true`，导致整体就绪条件 `obs.stableDone && obs.canaryDone` 永远为 `false`。此外，`OwnerReference` 只在删除父资源（`ModelDeployment`）时由 GC 级联清理，仅移除 `spec.canary` 时必须由 controller 主动调用 `client.IgnoreNotFound(r.Delete(...))` 删除 `<name>-canary`。
- **处理与预防**：在 `canary == nil` 分支中主动删除 `<name>-canary` 并将 `canaryDone = true`；envtest 和 e2e 均专门覆盖“移除 canary 后重新变为 Ready”的场景。

## 7. CRD marker 与 JSON tag 静默失效及 omitempty 陷阱

- **现象**：
  - `+kubebuilder:` marker 拼写错误时，`controller-gen` 直接跳过而不报错；
  - `status.canaryReadyReplicas` 标了 `omitempty`，值为 `0` 时 `kubectl get -o jsonpath` 返回空字符串 `""` 而不是 `"0"`。
- **根因**：`controller-gen` 对无法识别的 marker 采取静默忽略策略，不会中断生成流程；而 Go 的 JSON 序列化器遇到带 `omitempty` 的整数零值时会直接省略该键，导致 `jsonpath` 取不到字段而返回空串。
- **处理与预防**：
  - 每次修改 CRD 类型定义文件 `*_types.go` 后，按顺序执行 `make generate manifests` → `go vet` → 检查 `git diff config/crd/bases/`。
  - 在 `modeldeployment_validation_test.go` 中通过 envtest 覆盖 10 组非法值与 6 组边界值，确保 OpenAPI schema 校验真正生效。
  - e2e 断言 `status` 数值字段时改用 `json.Unmarshal` 反序列化 `-o json`，避免 `omitempty` 导致的空字符串误判。

## 8. make test-e2e 因 WSL 代理透传卡在 curl-metrics 拉镜像超时

- **现象**：在 WSL2 下执行 `make test-e2e`，`curl-metrics` Pod 持续处于 `Pending` / `ImagePullBackOff` 并触发 5 分钟超时，Pod 事件显示：
  `proxyconnect tcp: dial tcp 127.0.0.1:12450: connect: connection refused`。
- **根因**：WSL2 从宿主机继承了 `HTTP_PROXY=http://127.0.0.1:12450`，`kind create cluster` 将该环境变量透传进了节点容器的 `containerd`。节点容器拥有独立的 network namespace，其内部的 `127.0.0.1:12450` 指向容器自身而非宿主机代理，导致所有未通过 `kind load` 预载的外部镜像（如 `curlimages/curl:latest`、`busybox:1.36`）均无法拉取。
- **处理与预防**：删除旧集群后，清空回环代理变量再重新创建集群：
  ```bash
  make cleanup-test-e2e
  http_proxy= https_proxy= HTTP_PROXY= HTTPS_PROXY= all_proxy= ALL_PROXY= make test-e2e
  ```
  `scripts/demo.sh` 已内置检测：发现 `127.0.0.1`/`localhost` 代理时会在 `kind create` 阶段自动清空代理变量。

## 9. e2e 集群残留重跑导致 context 错指与 ClusterRoleBinding already exists

- **现象**：
  1. e2e 中途失败未清理集群时，下次执行 `setup-test-e2e` 会复用旧集群，但 `kubectl` 的 `current-context` 可能仍指向开发集群，导致后续 `make undeploy` / `make uninstall` 误删开发集群的 CRD 及所有实例。
  2. 即使 context 正确，重跑 e2e 时仍直接报 `ClusterRoleBinding already exists`（对象 `modelserve-operator-metrics-binding` 报 `already exists`）。
- **根因**：`setup-test-e2e` 检测到集群已存在后会跳过 `kind create`，不会切换 `kubectl` 的 `current-context`；同时 Kubebuilder 默认脚手架的收尾钩子 `AfterAll` 漏删了集群级的 `modelserve-operator-metrics-binding`。
- **处理与预防**：
  - 在测试套件前置钩子 `BeforeSuite` 开头加入 `verifyKubeContext()`，强制校验 `current-context == kind-$KIND_CLUSTER`，不匹配立刻失败。
  - 在 `AfterAll` 中补上 `kubectl delete clusterrolebinding modelserve-operator-metrics-binding --ignore-not-found`。

## 10. Makefile 配方行误用空格导致静默跳过构建

- **现象**：新增 `docker-build-model-server` target 时不小心用了空格缩进，`make` 既不报错也不执行命令，直接输出 `Nothing to be done`；因为本机已有旧镜像，`kind load` 照常成功，问题被掩盖直到检查 `make -n` 才发现。
- **根因**：GNU Make 要求配方行必须以 Tab 缩进；误用空格的行不会被解析为该 target 的命令列表，导致 target 退化为空规则而静默跳过构建，且被本地残留旧镜像掩盖。
- **处理与预防**：Makefile 配方行统一使用 Tab；修改 Makefile 后执行 `make -n <target>`（dry-run）检查实际展开的命令。
