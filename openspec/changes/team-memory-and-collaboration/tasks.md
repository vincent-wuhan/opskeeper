## 1. 前置核查

- [x] 1.1 核查第一层现状:主题(`store/mode.ts` localStorage)/accent(`store/theme.ts` persist)/结构视图态(`store/ui.ts` persist,partialize 刻意只含 sidebarCollapsed)/模型选择(`store/modelSelection.ts` persist)全部已持久化——第一层唯一真缺口 = 常用 Agent
- [x] 1.2 核查派发落点:`createSession({ agent_id })`(api/chat.ts:80)为唯一 persona 派发路径——Home 快捷卡(`Home.tsx:348`)与档案墙(Agents.tsx);虚拟 persona `'default'` 绑主输入框(`Home.tsx:327`)需排除
- [x] 1.3 定案(2026-10-08 用户确认):常用 Agent = 最近使用自动记录(非显式 pin);本 change 真实实现范围 = 第一层补齐,二/三层形态设计定稿保持分期

## 2. 第一层实现(本 change 真实实现)

- [x] 2.1 新增最近使用 Agent persist store:persona id + 时间戳,按最近使用排序,条目上限裁剪(8 条),排除虚拟 persona `'default'`;既有持久化(theme/mode/ui/modelSelection)回归验证不重做
       落地：`web/src/store/recentAgents.ts`。排序即衰减——没有计数与权重，越久没用越靠后直至被挤出上限 8。`sortByRecent` / `recentRanks` 是纯函数，排序依据由调用方传入。
- [x] 2.2 记录钩子:Home persona 快捷卡与档案墙 createSession 成功路径各挂一处记录;失败不记
       落地：`Home.tsx` 的 `startWith`、`Agents.tsx` 的卡片「开始对话」与详情弹窗「使用此助理」，共 3 处，均在 `createSession` 成功后、`navigate` 之前。`createSession` 另有 6 处调用不记：4 处绑虚拟 `default`，2 处（事件详情 / 群聊追问）不带 persona。
- [x] 2.3 排序消费:首页 persona 快捷卡与档案墙按最近使用排序;`ui.ts` partialize 不扩展(既有刻意决策)
       落地：首页快捷卡在**渲染时**排序（`agents` 只在挂载时拉一次，若在拉取时排，点完一张卡回来顺序还是旧的）；档案墙保留精选序 `BUILTIN_ORDER`，用过的提成最前面一个「最近使用」分组、不重复，搜索时不分组。
       更正(2026-12-21):原文写的是「⌘K Agent 面板」。⌘K 打开的是 `AgentSidePanel`——一个极简浮动聊天窗,不列 Agent,会话恒绑定虚拟 persona `default`,没有可排序的 Agent 列表。列 Agent 的入口是首页快捷卡(`Home.tsx`,此前无排序)与档案墙(`Agents.tsx`)。维护者确认本条落在后两处;不给 ⌘K 面板新增 Agent 选择器(超出「排序消费」,且会改变该面板「intentionally minimal」的定位)。
- [x] 2.4 测试:新 store 单测(记录/排序/衰减/上限/排除 default);派发后记录断言;面板与档案墙排序消费断言;既有测试只更新不删
       落地：`store/recentAgents.test.ts` 15 条（记录 / 排序与衰减 / 上限 / 排除 / 持久化 / 排序辅助）；`pages/Home.test.tsx` 6 条（新建文件，Home 此前无测试）；`pages/Agents.test.tsx` +7 条（钩子 3、分组 4）。既有测试只加 reset 未删。

## 3. 第二层形态定界(需后端,独立立项,本 change 不实现)

- [ ] 3.1 立项输入固化入 Design Doc:用户级记忆结构(偏好+事实+习惯,带来源时间)、chatruntime 会话开始注入点、前端记忆查看/编辑/删除入口形态
- [ ] 3.2 记忆安全约束固化:可见可删、不跨用户泄漏、注入条目可溯源

## 4. 第三层形态定界(需后端,独立立项,本 change 不实现)

- [ ] 4.1 立项输入固化入 Design Doc:会话共享复用事件群聊形态;oncall 排班(值班表/当前值班人/交接/告警路由/审批候选人联动)
- [ ] 4.2 治理边界固化:排班只影响路由与提醒及候选人范围,不改双签数量约束;与 IM 联动方式;Q6(org/多租户)为第三层实现前单独立项论证项

## 5. 验证

- [x] 5.1 `cd web && pnpm test` 全绿(exit 0),`pnpm typecheck` exit 0,`pnpm build` exit 0
       2026-12-22 实测：`pnpm test` 44 文件 / 415 用例全过；`pnpm typecheck` exit 0；`pnpm build` exit 0；`pnpm lint` 0 error（59 warning，与基线持平，本次改动未新增）。
- [ ] 5.2 走查:首页快捷卡与档案墙最近使用排序生效;偏好跨会话保留;双主题+双语下排序与展示正确
       状态（2026-12-22）：排序生效、偏好跨会话保留、双语三项已由自动化测试覆盖（`Home.test.tsx` 7 条、`Agents.test.tsx` 分组 5 条，含 en-US 各一条）。**双主题（亮/暗）下的展示未走查**——jsdom 不计算 CSS，需要在浏览器里看；新增的「最近使用」分组标题沿用了页面既有小标题的类名，亮色下的协调性未经人眼确认。保持未勾，等浏览器走查。
- [x] 5.3 复核 Non-Goals 全部未破:第一层无跨设备/无跨会话语义记忆;二/三层零实现代码;双签约束未改;无多租户重建
       2026-12-22 对照 diff 核实：store 只写 localStorage、不碰后端；二/三层零实现代码；未碰审批 / 双签 / tenant / org；`ui.ts` 的 partialize 仍只含 `sidebarCollapsed`；theme / mode / ui / modelSelection 未改。