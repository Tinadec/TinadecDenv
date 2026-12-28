# TinadecDenv 权限模型与管理入口指南

> 本文面向频道管理员、开发者与部署者，用清晰一致的口径说明 **“谁在什么范围内能做什么、冲突按什么顺序裁决、去哪个入口配置、被拦截了如何排查”**。底层引擎实现位于 `services/server/internal/perm/`（详见 `UNIFIED_PERMISSIONS_RFC.md`）。

---

## 一、权限层次一览（6 个概念各管什么）

| 层次 | 作用范围 | 典型取值 / 能力 | 权威配置入口 |
| --- | --- | --- | --- |
| **1. 账号状态与身份** | 全局 | Logto 官方账号（默认，含官方云与默认自托管）；仅 `-dev-local-auth` 或定制 License 允许本地账号 | `auth.lincube.top` 账号中心 |
| **2. 频道基础角色 (`base_role`)** | 单个频道 | `owner`（拥有者）/ `admin`（管理员）/ `member`（正式成员）/ `guest`（访客，默认 fail-closed） | 客户端 → **频道管理 → 成员与审批** |
| **3. 角色标签 (`role_tags`)** | 频道内可复用分组 | 如「核心研发」「内容审核」「安全管理员」，支持 Discord 式 `sort_order` 防越权阶梯 | 客户端 → **频道管理 → 权限与策略**（兼容 `/admin/` RBAC 矩阵） |
| **4. 群内角色 (`conversation_members.role`)** | 单个群聊 / 公告群 | `owner`（群主）/ `admin`（群管）/ `member`（群员）；管置顶、历史可见/TTL、群邀请审批、群成员升降级 | 群聊右侧抽屉 **Inspector → 群治理** |
| **5. 临时制裁 (`perm_member_sanctions`)** | 频道或群聊（可过期） | `ban`（封禁，拦兑换邀请）/ `mute`（禁言）/ `readonly`（只读）/ `slowmode`（慢速冷却） | 客户端 → **频道管理 → 封禁与审计** / **权限与策略** |
| **6. AI 伙伴边界** | 群聊 / 工作项 / Agent | `companion_policy`（`all`/`allowlist`/`none`）、`autonomous_agent_ids`（自主旁听）、**私有容器双重边界**（`操作者 ∈ 容器` 且 `Agent 拥有者 ∈ 容器`）、预算熔断 | 群聊右侧抽屉 + **频道管理 → 权限与策略** |

---

## 二、唯一权威裁决顺序（1 → 9）

每次受保护操作（含 IM 发消息、读历史、项目/文档/画布/Agent 调用）均按以下固定顺序裁决，命中即停：

1. **状态门禁**：停用账号、禁用 Agent、吊销令牌、锁定资源直接拒绝；
2. **临时制裁**：生效中的 `ban` / `mute` / `readonly` / `slowmode`（过期自动失效）；
3. **显式 Deny**：资源本身或父级继承的明确拒绝规则；
4. **私有容器 AI 双重边界**：在私有项目/容器内调用 Agent 必须满足 `actor ∈ container` 且 `agent.owner ∈ container`；
5. **直接资源覆写**：针对用户 / 角色标签 / 部门 / Agent 的 3 态覆写（`allow` / `deny` / `inherit`）；
6. **条件约束**：审批门槛、Token/费用预算熔断、工作流流转守卫、字段锁定、资源访问级别（`view < comment < suggest < edit < admin`）；
7. **层级与委派权限**：`owner`/`admin`、角色 `sort_order` 防越权、部门委派管理员衰减、项目权限方案；
8. **父级继承**：分类 → 群聊、项目 → 工作项/文档/画布、父文档 → 子文档（可设 `inherit_parent = false` 断开）；
9. **默认策略**：私有资源、访客、未共享 Agent 一律 fail-closed（`deny`）；普通正式成员在公开协作区按基线放行。

---

## 三、入口职责边界（去哪里改什么）

| 入口 | 定位 | 负责内容 | 不负责 |
| --- | --- | --- | --- |
| **客户端内「频道管理」**（`ChannelManageModal`） | **唯一的日常业务权限中心** | 频道资料、成员与 `base_role`、入群审批、群聊归档、邀请与 Office 节点、**角色/策略/制裁/访问审查（`UnifiedPolicyPanel`）**、踢人/封禁、审计摘要、退出/解散、**权限决策链排查** | 服务器磁盘、数据库备份、HTTPS/License、告警 Webhook |
| **群聊右侧抽屉**（`InspectorDrawer`） | **单群快速治理** | 群简介/置顶、群管升降级与群主转让、群专属邀请审批、历史可见范围/TTL、群内 AI 自主旁听与调用策略 | 频道级全局角色与跨群策略 |
| **工作台 → 组织治理**（`OrgGovernanceView`） | **组织架构与部门委派视图** | 部门树、部门可见性（`hidden`/`leader_only`）、委派管理员；可跳转或复用统一策略面板 | 实例运维 |
| **自部署后台 `/admin/`** | **实例级部署运维** | License 激活、存储目录/GC、热备份与调度、RTC/邮件/SSO、告警 Webhook（发往部署者自己的群）、`/metrics`、脱敏诊断包；保留 RBAC 矩阵仅用于兼容维护底层 `role_tags` | 日常群聊与单频道成员治理 |
| **官方运营后台 `/ops/`** | **仅官方平台运营** | 频道注册表、套餐/兑换码、官方中继观测、官方审计校验 | **不接触**自部署实例数据或自部署告警 Webhook |

---

## 四、唯一权限解释接口（排查“为什么被拒绝？”）

全系统统一使用 **`POST /api/v1/permissions/explain`** 作为唯一权威权限解释接口（调用 `PolicyEngine.EvaluatePolicy`）：

```json
{
  "actor_user_id": "usr_xxx（留空表示当前登录用户）",
  "resource_kind": "space",
  "resource_id": "chn_xxx",
  "action": "im.send_message"
}
```

返回完整的 `PolicyDecision`，包含：
- `allowed` / `effect`（`allow` | `deny`）
- `matched_layer`（命中第几层规则，如 `sanction` / `explicit_deny` / `default`）
- `reason_code` 与可读 `explanation`
- `trace[]`（逐层匹配轨迹）

> 旧版简版 `GET /api/v1/channel/permissions/explain` 已改为直接委托 `PolicyEngine.EvaluatePolicy`，不再维护第二套硬编码判断逻辑，确保与真实 IM/项目/Agent 拦截行为 100% 一致。

---

## 五、常见问题速查

- **Q：为什么在频道里是 `admin`，但在某个群聊或项目里仍操作不了？**  
  A：打开 **频道管理 → 封禁 / 审计 / 退出 → 权限决策链排查**，填入对应 `resource_kind` / `resource_id` / `action` 即可看到 `trace[]` 是命中了临时制裁、显式 Deny、资源锁还是私有边界。
- **Q：为什么普通成员开了 `friends_only` 私信策略后还能发消息？**  
  A：检查两人是否共同位于某个 **私密群**（`visibility = 'private'`）；仅共同在公开大厅会被视作 `channel_members`，不会被视作 `friends_only`。
- **Q：在哪里改密码、开 MFA / Passkey？**  
  A：默认所有官方云与自部署实例均统一走 **Lincube 官方账号中心**（`https://auth.lincube.top/account`）；本地密码与本地 TOTP 2FA 仅在 `-dev-local-auth` 或定制 License 显式放开时可用。
