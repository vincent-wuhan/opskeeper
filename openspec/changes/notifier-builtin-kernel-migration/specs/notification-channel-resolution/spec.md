## Purpose

规定渠道视图的安装时机与生命周期：由装配根在启动期安装一次，是启动期快照，卸载视图后
`BuildChannel` 与从未安装过视图的行为逐位相同。读取顺序（只读视图、不回落）与解析等价性
由 capability `notification-channel-resolution` 的既有 requirement 规定，本 delta 不重复。
## ADDED Requirements

### Requirement: 视图是启动期一次性安装的

渠道视图 MUST 由装配根在启动期安装一次；`InstallChannelResolver(nil)` MUST 卸载视图。
视图 MUST 是启动期快照：运行期对内核条目的变更不改变已安装视图的答案，重启后生效。

- **WHEN** `InstallChannelResolver(nil)` 之后调用 `BuildChannel`
- **THEN** 对任何渠道类型返回 `unknown channel type %q`，与从未安装过视图逐位相同

- **WHEN** 运行期 `Deactivate` 一个持有某渠道类型的包
- **THEN** 已安装视图对该类型的答案不变，直至进程重启

#### Scenario: 卸载视图后内置渠道也建不出来

- **WHEN** 安装视图、用一条 `webhook` spec 构造成功，随后 `InstallChannelResolver(nil)`，
  再用同一条 spec 构造
- **THEN** 第一次构造成功；第二次返回 `unknown channel type "webhook"`——旧 map 已随
  `notifier-legacy-map-removal` 删除，没有视图就没有任何渠道可建
