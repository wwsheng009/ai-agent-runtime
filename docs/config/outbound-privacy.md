# 消息出站隐私/脱敏

默认关闭。全局管理一套共享规则和一个全局开关；Provider 只决定使用全局规则还是本地规则；模型可以单独覆盖开关。

## 规则分工

- **全局开关**（`providers.privacy.enabled`）：所有 Provider 和模型的默认启用状态。开启时默认对所有 Provider 生效；关闭时默认不脱敏，只有模型显式 `privacy_enabled: true` 才开启。
- **全局规则**（`providers.privacy.rules`）：供继承全局规则的 Provider 使用。
- **Provider 规则来源**（`providers.items.<name>.privacy`）：只决定规则来源，不控制启用开关，也没有“继承全局开关”的概念。
  - `inherit_rules: true`（未写时默认；未配置 `privacy` 或没有本地规则时为真）：使用全局规则。
  - `inherit_rules: false` + `rules: [...]`：使用 Provider 本地规则。
  - 本地规则和全局规则不会合并。
- **模型开关**（`model_capabilities.<model>.privacy_enabled`）：`true` 强制开启，`false` 强制关闭，省略时跟随全局开关。查找顺序：请求的模型名 → 映射后的模型名 → `*` → 全局开关。

## 在全局页管理规则

- 主前端：打开「后端配置页」→「配置域」→「隐私/脱敏」，修改后点击「保存到文件」。
- aicli micro web client：打开顶部「隐私/脱敏」页签（窄屏下在「视图」菜单中），修改后点击「保存全局配置」。

首次打开时显示后端提供的四条预置正则，分别匹配消息中粘贴的 `Bearer` 令牌、`skey` 键值、`X-API-Key` / `api_key` 等键值，以及 `sk-` / `skey-` 开头的密钥文本。它们不改动请求本身的认证头。预置规则只覆盖常见格式，不能保证识别所有凭据。

可以增加、修改、删除和调整规则顺序。「恢复预置规则」需要确认，只替换当前全局规则草稿，保留开关状态，保存后才会生效。清空规则并保存会保留空列表，即使开启也不会替换任何内容。

如果消息里出现的是源码或日志片段（例如 `Authorization` 后面拼接 `Bearer` 和变量名），而不是真实令牌，预置的 Bearer 规则通常匹配不到。可在全局规则或 Provider 本地规则中添加一条正则，例如：

```yaml
- kind: regex
  pattern: '(?i)Authorization.*Bearer.*'
  replacement: '[REDACTED]'
```

该规则会连同同一行后面的内容一起替换，请控制匹配范围，避免误伤正文。

## 全局开关开启

全局开关打开后，所有 Provider 默认生效，不需要逐个 Provider 配置。未配置 `privacy` 的 Provider 默认继承全局规则；配置了本地规则的 Provider 使用本地规则。

若要排除某个模型，在该模型的「隐私/脱敏」中设为「关闭」。

## 只给一个模型使用全局预置

1. 保持全局开关关闭（默认）。未配置 `privacy` 的 Provider 会默认继承全局预置规则，无需单独配置继承。
2. 在模型配置中将目标模型的「隐私/脱敏」设为「开启」，其余模型保留「跟随全局开关」。保存 Provider，主前端还需点击「保存到文件」。

## 只给一个模型使用 Provider 本地规则

1. 在主前端的设置中编辑目标 Provider，打开「隐私/脱敏」；在 aicli micro web client 中，进入「配置」并编辑 Provider，找到「隐私/脱敏」区域。
2. 取消勾选「继承全局规则」，添加本地规则。添加一条「固定文本」规则，将 `星河计划` 替换为 `项目 A`；再添加一条「正则表达式」规则，匹配 `EMP-[0-9]+`，替换内容留空。
3. 在模型配置中选择目标模型，将「隐私/脱敏」改为「开启」（全局开关关闭时）或保留「跟随全局开关」（全局开关开启时）。其他模型保留「跟随全局开关」。保存 Provider。主前端还需在配置页面保存本次配置变更。

若请求中首次匹配到员工编号的文本为 `EMP-27 参与星河计划，EMP-27 向 EMP-35 汇报`，上游会收到 `[PRIVATE_1] 参与项目 A，[PRIVATE_1] 向 [PRIVATE_2] 汇报`。本地历史保留原文。编号只在一次请求内复用，模型回复里的占位符不会自动还原。

## YAML 示例

在现有 `config.yaml` 或分离的 `providers.yaml` 中合并以下字段，保留原有协议、地址和凭据配置。未配置 `providers.privacy` 时，全局默认关闭并提供预置规则。`shared-provider` 未配置 `privacy`，默认继承全局规则；`my-provider` 使用本地规则。

```yaml
providers:
  privacy:
    enabled: true
    rules:
      - kind: literal
        pattern: '星河计划'
        replacement: '项目 A'
      - kind: regex
        pattern: 'EMP-[0-9]+'
  items:
    shared-provider:
      model_capabilities:
        external-model:
          privacy_enabled: true
        ordinary-model:
          privacy_enabled: false
    my-provider:
      privacy:
        inherit_rules: false
        rules:
          - kind: literal
            pattern: '星河计划'
            replacement: '项目 A'
          - kind: regex
            pattern: 'EMP-[0-9]+'
      model_capabilities:
        external-model:
          privacy_enabled: true
```

- 自定义全局规则写在 `providers.privacy`（与 `items` 同级），包含 `enabled` 和 `rules`，规则格式同上。自定义列表会替代预置，不会自动补齐。`rules: []` 表示清空。
- Provider 的 `privacy` 只包含 `inherit_rules` 和本地 `rules`。省略 `privacy`、或省略 `inherit_rules` 且没有本地规则时，默认继承全局规则；存在本地规则且未写 `inherit_rules` 时按本地规则处理（兼容旧配置）。旧的 `inherit_global` 会作为 `inherit_rules` 的别名读取；旧的 Provider 级 `enabled` 已移除。
- `literal` 为区分大小写的固定文本，也是省略 `kind` 时的默认值。`regex` 使用 Go 正则语法。建议用 YAML 单引号保留反斜杠。空模式、非法正则和能匹配空字符串的正则无法通过配置校验。
- 规则从上到下执行，后一条也会处理前一条的替换结果。替换值按字面写入，`$1` 不引用捕获组。留空或省略时生成编号占位符。未添加规则时不会替换文本。
- 无法处理消息或替换导致单次请求累计扩张超过 16 MiB 时，中止该次发送。网关改选 Provider 时，按新目标的规则重新处理原始消息。请为所有可能接收敏感内容的备用 Provider 配置规则。

## 范围与限制

处理 OpenAI、Anthropic、Gemini 和 Codex 消息中的文本，包括系统指令、对话历史、回传的推理文本、工具调用参数中的字符串值及工具结果文本。覆盖普通、流式、WebSocket 和远程压缩请求。每个文本字段独立匹配，跨字段拼接的内容无法命中同一条规则。

此功能不扫描图片、二进制附件、加密内容、请求头、工具定义或 JSON 键名，也不清理本地历史、日志、配置备份或已发送的数据。配置文件和配置编辑接口包含明文规则，请限制配置访问权限，尽量用正则匹配敏感值，避免把真实密钥写入规则。
