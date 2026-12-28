const tg = window.Telegram && window.Telegram.WebApp ? window.Telegram.WebApp : null;

const WEEKDAYS = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"];
const VIEW_ORDER = ["overview", "schedules", "usage", "config", "files", "system"];

const I18N = {
  en: {
    "app.title": "Tgbot Dashboard",
    "gate.default": "Open this page from your Telegram Bot using /panel or the Dashboard button.",
    "gate.openFromTg": "Open this dashboard from your Telegram Bot using /panel or the Dashboard button.",
    "gate.authFailed": "Authentication failed.",
    "gate.connFailed": "Connection failed: {msg}",
    "aria.switchBot": "Switch bot",
    "aria.nav": "Navigation",
    "btn.refresh": "Refresh",
    "btn.stop": "Stop",
    "btn.catalog": "Catalog",
    "btn.loading": "Loading...",
    "btn.setModel": "Set Model",
    "btn.useDefault": "Use Default",
    "btn.retryOutbox": "Retry Outbox",
    "btn.clear": "Clear",
    "btn.clearHistory": "Clear History",
    "btn.resetMemory": "Reset Memory",
    "btn.new": "New",
    "btn.create": "Create",
    "btn.cancel": "Cancel",
    "btn.pause": "Pause",
    "btn.resume": "Resume",
    "btn.runs": "Runs",
    "btn.delete": "Delete",
    "btn.restart": "Restart",
    "btn.saveMemory": "Save Memory",
    "btn.saveReload": "Save and Reload",
    "btn.savePrivateSkill": "Save Private Override",
    "btn.saveGlobalSkill": "Save Global Skill",
    "btn.close": "Close",
    "btn.addMcp": "Add MCP Server",
    "btn.up": "Up",
    "btn.sendToChat": "Send to Chat",
    "btn.reloadAll": "Reload All",
    "btn.run": "Run",
    "sheet.newSchedule": "New Schedule",
    "section.runtime": "Runtime",
    "section.providerModel": "Provider and Model",
    "section.queueOutbox": "Queue and Outbox",
    "section.activity": "Activity",
    "section.conversation": "Conversation",
    "section.scheduledTasks": "Scheduled Tasks",
    "section.dailyTurns": "Daily Turns (14D)",
    "section.byProvider": "By Provider",
    "section.allBots": "All Bots",
    "section.globalSkills": "Global Skills",
    "section.doctor": "Doctor",
    "label.provider": "Provider",
    "label.model": "Model",
    "label.queue": "Queue",
    "label.schedules": "Schedules",
    "label.timeout": "Timeout",
    "label.timezone": "Timezone",
    "label.kind": "Kind",
    "label.name": "Name",
    "label.frequency": "Frequency",
    "label.days": "Days",
    "label.time": "Time (HH:MM)",
    "label.dateTime": "Date and Time (YYYY-MM-DD HH:MM)",
    "label.interval": "Interval (e.g. 30m, 2h)",
    "label.misfire": "Misfire",
    "label.reminderText": "Reminder Text",
    "label.agentPrompt": "Agent Prompt",
    "opt.reminder": "Reminder",
    "opt.agentTask": "Agent Task",
    "opt.daily": "Daily",
    "opt.weekly": "Weekly",
    "opt.once": "Once",
    "opt.interval": "Interval",
    "ph.modelSearch": "Search or enter model ID",
    "ph.schName": "Morning check",
    "ph.schPayload": "Message or prompt",
    "ph.soul": "Bot system instructions",
    "ph.mcpCmd": "command",
    "ph.mcpArgs": "Args separated by spaces (optional)",
    "ph.mcpEnv": "KEY=@env:VAR (one per line, optional)",
    "period.today": "Today",
    "period.week": "7D",
    "period.month": "30D",
    "period.all": "All",
    "stat.turns": "Turns",
    "stat.inputCached": "Input / Cached",
    "stat.outputReason": "Output / Reason",
    "stat.cost": "Cost",
    "sub.memory": "Memory",
    "sub.soul": "Soul",
    "sub.skills": "Skills",
    "sub.mcp": "MCP",
    "tab.home": "Status",
    "tab.tasks": "Tasks",
    "tab.usage": "Usage",
    "tab.config": "Config",
    "tab.files": "Files",
    "tab.system": "System",
    "day.Mon": "Mon",
    "day.Tue": "Tue",
    "day.Wed": "Wed",
    "day.Thu": "Thu",
    "day.Fri": "Fri",
    "day.Sat": "Sat",
    "day.Sun": "Sun",
    "live.connecting": "Connecting",
    "live.live": "Live",
    "live.offline": "Offline",
    "status.idle": "Idle",
    "status.ready": "Ready for tasks",
    "status.running": "Running #{id}",
    "status.working": "Working",
    "status.runningMeta": "{action} - {steps} steps - {sec}s",
    "status.default": "default",
    "badge.active": "Active",
    "badge.paused": "Paused",
    "badge.running": "running",
    "badge.stopped": "stopped",
    "badge.stopping": "stopping",
    "badge.failed": "failed",
    "source.bot": "bot",
    "source.global": "global",
    "activity.empty": "No live events yet.",
    "activity.turnStart": "Turn started (#{id})",
    "activity.tool": "Tool: {tool} (step {steps})",
    "activity.toolDone": "Tool done: {tool}",
    "activity.toolFailed": "Tool failed: {tool}",
    "activity.turnEnd": "Turn {status}{extra}",
    "activity.scheduleUpdate": "Schedule update{extra}",
    "activity.finished": "finished",
    "toast.reqFailed": "Request failed ({status})",
    "toast.providerUpdated": "Provider updated",
    "toast.noModels": "No catalog models returned",
    "toast.modelSet": "Model set: {model}",
    "toast.modelDefault": "Using provider default",
    "toast.stopRequested": "Stop requested",
    "toast.retryTriggered": "Retry triggered",
    "toast.cancelledJob": "Cancelled #{id}",
    "toast.cleared": "Cleared",
    "toast.reset": "Reset",
    "toast.paused": "Paused",
    "toast.resumed": "Resumed",
    "toast.cancelRequested": "Cancel requested",
    "toast.deleted": "Deleted",
    "toast.schCreated": "Schedule created",
    "toast.memorySaved": "MEMORY.md saved",
    "toast.soulSaved": "Soul saved and reloaded",
    "toast.enterSkillName": "Enter a skill name first",
    "toast.skillSaved": "Skill saved",
    "toast.skillDeleted": "Skill deleted",
    "toast.mcpAdded": "MCP server added",
    "toast.deletedName": "Deleted {name}",
    "toast.sentToChat": "Sent to Telegram chat",
    "toast.restartedName": "Restarted {name}",
    "toast.stoppedName": "Stopped {name}",
    "toast.reloaded": "Reloaded",
    "toast.nameRequired": "Name is required",
    "toast.globalSkillSaved": "Global skill saved",
    "toast.globalSkillDeleted": "Global skill deleted",
    "empty.queue": "Queue is empty.",
    "empty.schedules": "No scheduled tasks.",
    "empty.runs": "No runs recorded.",
    "empty.usage": "No usage recorded in this period.",
    "empty.data": "No data.",
    "empty.skills": "No skills yet.",
    "empty.mcp": "No MCP servers configured.",
    "empty.dir": "Directory is empty.",
    "empty.globalSkills": "No global skills.",
    "queue.scheduleTag": "[schedule] ",
    "queue.outboxTitle": "Outbox #{id} (attempts: {attempts})",
    "queue.pendingDelivery": "Pending delivery",
    "sch.next": "{kind} - next: {time}",
    "usage.chartTip": "{date} - {turns} turns - ${cost}",
    "usage.providerSub": "{turns} turns - in={input} - out={output}",
    "mcp.envPrefix": " - env: ",
    "skill.newPrivate": "{name} (new private)",
    "skill.defaultDesc": "Describe when to use this skill",
    "skill.defaultBody": "Instructions here.",
    "skill.globalDesc": "Describe this shared skill",
    "file.truncated": " (truncated)",
    "file.binary": "Binary file ({size})",
    "confirm.clearHistory": "Clear conversation history and provider session?",
    "confirm.resetMemory": "Reset conversation history and MEMORY.md to default?",
    "confirm.deleteSchedule": "Delete schedule {name}?",
    "confirm.deleteSkill": "Delete private skill {name}?",
    "confirm.deleteGlobalSkill": "Delete global skill {name}?",
    "btn.searchHistory": "Search History",
    "btn.search": "Search",
    "btn.runNow": "Run Now",
    "btn.history": "History",
    "btn.revert": "Revert",
    "btn.previewPrompt": "Preview System Prompt",
    "btn.test": "Test",
    "btn.enable": "Enable",
    "btn.disable": "Disable",
    "btn.on": "On",
    "btn.off": "Off",
    "section.webhooks": "Webhooks",
    "section.usageCaps": "Usage Caps",
    "sheet.searchHistory": "Search History",
    "sheet.history": "Revision History",
    "sheet.promptPreview": "System Prompt",
    "sheet.newWebhook": "New Webhook",
    "label.modelOverride": "Model Override (optional)",
    "label.precheckCmd": "Precheck Command (0-token shell filter)",
    "label.promptTemplate": "Prompt Template",
    "opt.isolated": "Run in isolated session",
    "opt.silentIfEmpty": "Silent if nothing new ([SILENT])",
    "opt.rememberLastRun": "Include previous run summary",
    "setting.autoMemory": "Auto Memory Capture",
    "setting.autoMemorySub": "Extract durable preferences after chats",
    "setting.voiceReply": "Voice Replies (TTS)",
    "setting.voiceReplySub": "Send optional voice notes with replies",
    "setting.ttsUnavailable": "Set TGBOT_TTS_PROVIDER to enable TTS",
    "ph.searchMessages": "Search messages",
    "badge.isolated": "Isolated",
    "badge.precheck": "Precheck",
    "badge.silent": "Silent",
    "badge.backoff": "Backoff ({n} fails)",
    "badge.disabled": "Disabled",
    "badge.risk": "Risk: {n}",
    "badge.healthy": "Healthy",
    "badge.unhealthy": "Unhealthy",
    "badge.timeout": "Timeout",
    "badge.unchecked": "Unchecked",
    "empty.search": "No matching messages.",
    "empty.history": "No revisions saved yet.",
    "empty.webhooks": "No webhooks configured.",
    "toast.runTriggered": "Task run triggered",
    "toast.reverted": "Reverted",
    "toast.webhookCreated": "Webhook created (copy secret now)",
    "toast.mcpTested": "MCP health: {status}",
    "toast.saved": "Saved",
    "cap.dailyUsd": "Daily USD",
    "cap.monthlyUsd": "Monthly USD",
    "cap.dailyTokens": "Daily Tokens",
    "cap.monthlyTokens": "Monthly Tokens",
    "cap.stops": "Stops: {mode}",
    "confirm.deleteWebhook": "Delete webhook {name}?",
    "confirm.revert": "Revert to this revision?",
    "setting.turnSummary": "Turn Summary Footer",
    "setting.turnSummarySub": "Append provider, duration, tokens and cost to replies",
    "setting.chatLang": "Chat Language",
    "setting.chatLangSub": "Language for Telegram status messages and menus",
    "lang.auto": "Auto",
    "hint.nextTurn": "Changes take effect on the next turn.",
    "ph.skillSearch": "Search skills",
    "filter.all": "All",
    "filter.enabled": "Enabled",
    "filter.disabled": "Disabled",
    "filter.global": "Global",
    "filter.bot": "Bot",
    "filter.override": "Override",
    "filter.risk": "Risk",
    "badge.override": "Override",
    "badge.disabledBy": "Off: {n}",
    "badge.overriddenBy": "Over: {n}",
    "badge.envOk": "Set: {name}",
    "badge.envMissing": "Missing: {name}",
    "badge.envBlocked": "Blocked: {name}",
    "badge.mcpIsolated": "Isolated",
    "btn.compareGlobal": "Compare Global",
    "btn.hideGlobal": "Hide Global",
    "btn.restoreGlobal": "Restore Global",
    "btn.promoteGlobal": "Promote to Global",
    "btn.copy": "Copy",
    "btn.addFile": "Add File",
    "btn.save": "Save",
    "btn.edit": "Edit",
    "btn.importJson": "Import JSON",
    "btn.import": "Import",
    "btn.tools": "Tools ({n})",
    "section.skillShare": "Share Skill",
    "section.companionFiles": "Companion Files",
    "section.globalMcp": "Global MCP Servers",
    "sheet.companionFile": "Companion File",
    "sheet.addMcp": "Add MCP Server",
    "sheet.editMcp": "Edit MCP Server",
    "sheet.importMcp": "Import MCP JSON",
    "label.filePath": "Relative Path",
    "label.presets": "Presets",
    "label.transport": "Transport",
    "label.command": "Command",
    "label.args": "Arguments (quotes supported)",
    "label.env": "Environment (KEY=@env:VAR, one per line)",
    "label.url": "URL",
    "label.headers": "Headers (KEY=VALUE, one per line)",
    "ph.mcpHeaders": "Authorization=Bearer @env:API_TOKEN",
    "hint.mcpSecret": "Literal values show as [configured] when editing and are preserved automatically. Use @env:VAR to reference service env vars safely.",
    "hint.importMcp": "Paste Claude Desktop / Cursor {\"mcpServers\": {...}}, VS Code {\"servers\": {...}}, array, or single server JSON.",
    "opt.overwriteExisting": "Overwrite existing servers with the same name",
    "empty.files": "No companion files.",
    "empty.tools": "No tools reported.",
    "confirm.restoreGlobalSkill": "Remove private override {name} and restore the global skill?",
    "confirm.restoreGlobalMcp": "Remove private override {name} and restore the global MCP server?",
    "confirm.deleteFile": "Delete companion file {path}?",
    "confirm.deleteMcp": "Delete MCP server {name}?",
    "toast.mcpUpdated": "MCP server updated",
    "toast.mcpImported": "Imported {n}, skipped {s}",
    "toast.promoted": "Promoted to global skills",
    "toast.copied": "Copied to {bot}",
    "toast.fileSaved": "File saved",
    "toast.fileDeleted": "File deleted",
    "toast.presetApplied": "Preset loaded: {name}",
    "mcp.metaTools": "{n} tools",
    "mcp.metaLatency": "{ms}ms",
  },
  zh: {
    "app.title": "Tgbot 控制台",
    "gate.default": "请在 Telegram Bot 中通过 /panel 或 Dashboard 按钮打开此页面。",
    "gate.openFromTg": "请在 Telegram Bot 中通过 /panel 或 Dashboard 按钮打开控制台。",
    "gate.authFailed": "认证失败。",
    "gate.connFailed": "连接失败：{msg}",
    "aria.switchBot": "切换 Bot",
    "aria.nav": "导航",
    "btn.refresh": "刷新",
    "btn.stop": "停止",
    "btn.catalog": "模型列表",
    "btn.loading": "加载中...",
    "btn.setModel": "设置模型",
    "btn.useDefault": "使用默认",
    "btn.retryOutbox": "重试发送",
    "btn.clear": "清空",
    "btn.clearHistory": "清空对话",
    "btn.resetMemory": "重置记忆",
    "btn.new": "新建",
    "btn.create": "创建",
    "btn.cancel": "取消",
    "btn.pause": "暂停",
    "btn.resume": "恢复",
    "btn.runs": "记录",
    "btn.delete": "删除",
    "btn.restart": "重启",
    "btn.saveMemory": "保存记忆",
    "btn.saveReload": "保存并重载",
    "btn.savePrivateSkill": "保存私有覆盖",
    "btn.saveGlobalSkill": "保存全局 Skill",
    "btn.close": "关闭",
    "btn.addMcp": "添加 MCP 服务",
    "btn.up": "上级",
    "btn.sendToChat": "发送到对话",
    "btn.reloadAll": "全部重载",
    "btn.run": "运行",
    "sheet.newSchedule": "新建定时任务",
    "section.runtime": "运行状态",
    "section.providerModel": "Provider 与模型",
    "section.queueOutbox": "队列与待发",
    "section.activity": "实时日志",
    "section.conversation": "会话管理",
    "section.scheduledTasks": "定时任务",
    "section.dailyTurns": "每日轮次（14天）",
    "section.byProvider": "按 Provider 统计",
    "section.allBots": "全部 Bot",
    "section.globalSkills": "全局 Skills",
    "section.doctor": "健康检查",
    "label.provider": "Provider",
    "label.model": "模型",
    "label.queue": "队列",
    "label.schedules": "定时任务",
    "label.timeout": "超时",
    "label.timezone": "时区",
    "label.kind": "类型",
    "label.name": "名称",
    "label.frequency": "频率",
    "label.days": "星期",
    "label.time": "时间（HH:MM）",
    "label.dateTime": "日期时间（YYYY-MM-DD HH:MM）",
    "label.interval": "间隔（如 30m、2h）",
    "label.misfire": "错过策略",
    "label.reminderText": "提醒内容",
    "label.agentPrompt": "Agent 提示词",
    "opt.reminder": "提醒",
    "opt.agentTask": "Agent 任务",
    "opt.daily": "每天",
    "opt.weekly": "每周",
    "opt.once": "单次",
    "opt.interval": "间隔",
    "ph.modelSearch": "搜索或输入模型 ID",
    "ph.schName": "早间检查",
    "ph.schPayload": "提醒内容或提示词",
    "ph.soul": "Bot 系统指令",
    "ph.mcpCmd": "命令",
    "ph.mcpArgs": "空格分隔的参数（可选）",
    "ph.mcpEnv": "KEY=@env:VAR（每行一个，可选）",
    "period.today": "今天",
    "period.week": "7天",
    "period.month": "30天",
    "period.all": "全部",
    "stat.turns": "轮次",
    "stat.inputCached": "输入 / 缓存",
    "stat.outputReason": "输出 / 推理",
    "stat.cost": "费用",
    "sub.memory": "记忆",
    "sub.soul": "人设",
    "sub.skills": "Skills",
    "sub.mcp": "MCP",
    "tab.home": "状态",
    "tab.tasks": "定时",
    "tab.usage": "用量",
    "tab.config": "配置",
    "tab.files": "文件",
    "tab.system": "系统",
    "day.Mon": "周一",
    "day.Tue": "周二",
    "day.Wed": "周三",
    "day.Thu": "周四",
    "day.Fri": "周五",
    "day.Sat": "周六",
    "day.Sun": "周日",
    "live.connecting": "连接中",
    "live.live": "实时",
    "live.offline": "离线",
    "status.idle": "空闲",
    "status.ready": "等待任务",
    "status.running": "执行中 #{id}",
    "status.working": "处理中",
    "status.runningMeta": "{action} - {steps} 步 - {sec}s",
    "status.default": "默认",
    "badge.active": "启用",
    "badge.paused": "已暂停",
    "badge.running": "运行中",
    "badge.stopped": "已停止",
    "badge.stopping": "停止中",
    "badge.failed": "异常",
    "source.bot": "私有",
    "source.global": "全局",
    "activity.empty": "暂无实时事件。",
    "activity.turnStart": "任务开始（#{id}）",
    "activity.tool": "工具：{tool}（第 {steps} 步）",
    "activity.toolDone": "工具完成：{tool}",
    "activity.toolFailed": "工具失败：{tool}",
    "activity.turnEnd": "任务结束：{status}{extra}",
    "activity.scheduleUpdate": "定时任务更新{extra}",
    "activity.finished": "已完成",
    "toast.reqFailed": "请求失败（{status}）",
    "toast.providerUpdated": "Provider 已更新",
    "toast.noModels": "未返回模型列表",
    "toast.modelSet": "已设置模型：{model}",
    "toast.modelDefault": "已恢复 Provider 默认模型",
    "toast.stopRequested": "已请求停止",
    "toast.retryTriggered": "已触发重试",
    "toast.cancelledJob": "已取消 #{id}",
    "toast.cleared": "已清空",
    "toast.reset": "已重置",
    "toast.paused": "已暂停",
    "toast.resumed": "已恢复",
    "toast.cancelRequested": "已请求取消",
    "toast.deleted": "已删除",
    "toast.schCreated": "已创建定时任务",
    "toast.memorySaved": "已保存 MEMORY.md",
    "toast.soulSaved": "已保存人设并重载",
    "toast.enterSkillName": "请先输入 Skill 名称",
    "toast.skillSaved": "Skill 已保存",
    "toast.skillDeleted": "Skill 已删除",
    "toast.mcpAdded": "已添加 MCP 服务",
    "toast.deletedName": "已删除 {name}",
    "toast.sentToChat": "已发送到 Telegram 对话",
    "toast.restartedName": "已重启 {name}",
    "toast.stoppedName": "已停止 {name}",
    "toast.reloaded": "已重载",
    "toast.nameRequired": "请填写名称",
    "toast.globalSkillSaved": "全局 Skill 已保存",
    "toast.globalSkillDeleted": "全局 Skill 已删除",
    "empty.queue": "队列为空。",
    "empty.schedules": "暂无定时任务。",
    "empty.runs": "暂无执行记录。",
    "empty.usage": "该时间段暂无用量记录。",
    "empty.data": "暂无数据。",
    "empty.skills": "暂无 Skill。",
    "empty.mcp": "尚未配置 MCP 服务。",
    "empty.dir": "目录为空。",
    "empty.globalSkills": "暂无全局 Skill。",
    "queue.scheduleTag": "[定时] ",
    "queue.outboxTitle": "待发 #{id}（重试次数：{attempts}）",
    "queue.pendingDelivery": "等待发送",
    "sch.next": "{kind} - 下次：{time}",
    "usage.chartTip": "{date} - {turns} 轮 - ${cost}",
    "usage.providerSub": "{turns} 轮 - 输入={input} - 输出={output}",
    "mcp.envPrefix": " - 环境变量：",
    "skill.newPrivate": "{name}（新建私有）",
    "skill.defaultDesc": "说明何时使用此 Skill",
    "skill.defaultBody": "在此填写指令。",
    "skill.globalDesc": "说明此共享 Skill 的用途",
    "file.truncated": "（已截断）",
    "file.binary": "二进制文件（{size}）",
    "confirm.clearHistory": "确定清空对话历史和 Provider 会话吗？",
    "confirm.resetMemory": "确定清空对话历史并重置 MEMORY.md 吗？",
    "confirm.deleteSchedule": "确定删除定时任务 {name} 吗？",
    "confirm.deleteSkill": "确定删除私有 Skill {name} 吗？",
    "confirm.deleteGlobalSkill": "确定删除全局 Skill {name} 吗？",
    "btn.searchHistory": "搜索历史",
    "btn.search": "搜索",
    "btn.runNow": "立即执行",
    "btn.history": "历史版本",
    "btn.revert": "回滚",
    "btn.previewPrompt": "预览完整 Prompt",
    "btn.test": "测试",
    "btn.enable": "启用",
    "btn.disable": "禁用",
    "btn.on": "已开启",
    "btn.off": "已关闭",
    "section.webhooks": "Webhooks",
    "section.usageCaps": "费用与 Token 上限",
    "sheet.searchHistory": "搜索历史记录",
    "sheet.history": "历史版本",
    "sheet.promptPreview": "完整 System Prompt",
    "sheet.newWebhook": "新建 Webhook",
    "label.modelOverride": "指定模型（可选）",
    "label.precheckCmd": "前置检查命令（0 Token 过滤）",
    "label.promptTemplate": "提示词模板",
    "opt.isolated": "使用独立会话执行",
    "opt.silentIfEmpty": "无新内容时静默（[SILENT]）",
    "opt.rememberLastRun": "附带上次运行摘要",
    "setting.autoMemory": "自动记忆提炼",
    "setting.autoMemorySub": "对话结束后自动提取偏好与关键决策",
    "setting.voiceReply": "语音回复（TTS）",
    "setting.voiceReplySub": "回复时附带发送语音消息",
    "setting.ttsUnavailable": "请先配置 TGBOT_TTS_PROVIDER",
    "ph.searchMessages": "输入关键词搜索",
    "badge.isolated": "独立会话",
    "badge.precheck": "前置检查",
    "badge.silent": "可静默",
    "badge.backoff": "退避中（失败 {n} 次）",
    "badge.disabled": "已禁用",
    "badge.risk": "风险: {n}",
    "badge.healthy": "正常",
    "badge.unhealthy": "异常",
    "badge.timeout": "超时",
    "badge.unchecked": "未检测",
    "empty.search": "未找到匹配消息。",
    "empty.history": "暂无历史版本。",
    "empty.webhooks": "暂无 Webhook。",
    "toast.runTriggered": "已触发立即执行",
    "toast.reverted": "已回滚",
    "toast.webhookCreated": "已创建 Webhook，请保存密钥",
    "toast.mcpTested": "MCP 状态：{status}",
    "toast.saved": "已保存",
    "cap.dailyUsd": "每日费用 (USD)",
    "cap.monthlyUsd": "每月费用 (USD)",
    "cap.dailyTokens": "每日 Tokens",
    "cap.monthlyTokens": "每月 Tokens",
    "cap.stops": "拦截范围：{mode}",
    "confirm.deleteWebhook": "确定删除 Webhook {name} 吗？",
    "confirm.revert": "确定回滚到此版本吗？",
    "setting.turnSummary": "单轮摘要尾注",
    "setting.turnSummarySub": "在回复末尾附加 Provider、耗时、Tokens 与费用",
    "setting.chatLang": "聊天语言",
    "setting.chatLangSub": "Telegram 进度提示与菜单的语言",
    "lang.auto": "自动",
    "hint.nextTurn": "修改将在下一轮对话生效。",
    "ph.skillSearch": "搜索 Skill",
    "filter.all": "全部",
    "filter.enabled": "已启用",
    "filter.disabled": "已禁用",
    "filter.global": "全局",
    "filter.bot": "私有",
    "filter.override": "覆盖全局",
    "filter.risk": "风险",
    "badge.override": "覆盖全局",
    "badge.disabledBy": "禁用: {n}",
    "badge.overriddenBy": "覆盖: {n}",
    "badge.envOk": "已设置: {name}",
    "badge.envMissing": "缺失: {name}",
    "badge.envBlocked": "禁止引用: {name}",
    "badge.mcpIsolated": "已隔离",
    "btn.compareGlobal": "查看全局原版",
    "btn.hideGlobal": "隐藏全局原版",
    "btn.restoreGlobal": "还原为全局",
    "btn.promoteGlobal": "提升为全局",
    "btn.copy": "复制",
    "btn.addFile": "添加文件",
    "btn.save": "保存",
    "btn.edit": "编辑",
    "btn.importJson": "导入 JSON",
    "btn.import": "导入",
    "btn.tools": "工具 ({n})",
    "section.skillShare": "分发 Skill",
    "section.companionFiles": "配套文件",
    "section.globalMcp": "全局 MCP 服务",
    "sheet.companionFile": "配套文件",
    "sheet.addMcp": "添加 MCP 服务",
    "sheet.editMcp": "编辑 MCP 服务",
    "sheet.importMcp": "导入 MCP JSON",
    "label.filePath": "相对路径",
    "label.presets": "常用预设",
    "label.transport": "传输方式",
    "label.command": "命令",
    "label.args": "参数（支持引号）",
    "label.env": "环境变量（KEY=@env:VAR，每行一个）",
    "label.url": "地址 URL",
    "label.headers": "请求头（KEY=VALUE，每行一个）",
    "ph.mcpHeaders": "Authorization=Bearer @env:API_TOKEN",
    "hint.mcpSecret": "编辑时明文值显示为 [configured] 并自动保留。推荐使用 @env:VAR 安全引用服务环境变量。",
    "hint.importMcp": "支持粘贴 Claude Desktop / Cursor {\"mcpServers\": {...}}、VS Code {\"servers\": {...}}、数组或单个服务 JSON。",
    "opt.overwriteExisting": "覆盖同名已有服务",
    "empty.files": "暂无配套文件。",
    "empty.tools": "暂无返回工具。",
    "confirm.restoreGlobalSkill": "确定删除私有覆盖 {name} 并还原为全局 Skill 吗？",
    "confirm.restoreGlobalMcp": "确定删除私有覆盖 {name} 并还原为全局 MCP 服务吗？",
    "confirm.deleteFile": "确定删除配套文件 {path} 吗？",
    "confirm.deleteMcp": "确定删除 MCP 服务 {name} 吗？",
    "toast.mcpUpdated": "MCP 服务已更新",
    "toast.mcpImported": "已导入 {n} 个，跳过 {s} 个",
    "toast.promoted": "已提升为全局 Skill",
    "toast.copied": "已复制到 {bot}",
    "toast.fileSaved": "文件已保存",
    "toast.fileDeleted": "文件已删除",
    "toast.presetApplied": "已填充预设：{name}",
    "mcp.metaTools": "{n} 个工具",
    "mcp.metaLatency": "{ms}ms",
  },
};

/* ---------- Apple Fluid Physics Engine ---------- */

const reducedMotionQuery = window.matchMedia ? window.matchMedia("(prefers-reduced-motion: reduce)") : null;
function prefersReducedMotion() {
  return Boolean(reducedMotionQuery && reducedMotionQuery.matches);
}

// Apple WWDC 2018 rubber-band resistance past a boundary
function rubberband(overshoot, dimension, constant = 0.55) {
  const abs = Math.abs(overshoot);
  const safeDim = Math.max(1, dimension);
  const sign = overshoot < 0 ? -1 : 1;
  return sign * ((abs * safeDim * constant) / (safeDim + constant * abs));
}

// Apple WWDC 2018 exponential deceleration projection
function project(velocityPxPerSec, decelerationRate = 0.998) {
  return ((velocityPxPerSec / 1000) * decelerationRate) / (1 - decelerationRate);
}

// Interruptible, velocity-preserving spring using Apple (dampingRatio, response) parameters
function createSpring(initial, opts = {}, onUpdate, onSettle) {
  let value = initial;
  let velocity = 0;
  let target = initial;
  let dampingRatio = opts.dampingRatio ?? 1.0;
  let response = opts.response ?? 0.34;
  const precision = opts.precision ?? 0.05;
  let rafId = 0;
  let lastTime = 0;

  function step(now) {
    const dt = lastTime ? Math.min((now - lastTime) / 1000, 0.032) : 1 / 60;
    lastTime = now;
    const omega = (2 * Math.PI) / Math.max(0.08, response);
    const stiffness = omega * omega;
    const damping = 2 * dampingRatio * omega;
    const force = -stiffness * (value - target) - damping * velocity;
    velocity += force * dt;
    value += velocity * dt;

    const settled = Math.abs(value - target) <= precision && Math.abs(velocity) <= precision * 4;
    if (settled) {
      value = target;
      velocity = 0;
      rafId = 0;
      lastTime = 0;
      onUpdate(value);
      if (onSettle) onSettle(value);
      return;
    }
    onUpdate(value);
    rafId = requestAnimationFrame(step);
  }

  function start() {
    if (!rafId) {
      lastTime = 0;
      rafId = requestAnimationFrame(step);
    }
  }

  return {
    get value() { return value; },
    get velocity() { return velocity; },
    setTarget(next, nextOpts) {
      target = next;
      if (nextOpts) {
        if (nextOpts.dampingRatio !== undefined) dampingRatio = nextOpts.dampingRatio;
        if (nextOpts.response !== undefined) response = nextOpts.response;
        if (nextOpts.velocity !== undefined) velocity = nextOpts.velocity;
      }
      if (prefersReducedMotion()) {
        this.snap(next);
        if (onSettle) onSettle(next);
        return;
      }
      start();
    },
    snap(next) {
      if (rafId) {
        cancelAnimationFrame(rafId);
        rafId = 0;
      }
      lastTime = 0;
      value = next;
      target = next;
      velocity = 0;
      onUpdate(value);
    },
    stop() {
      if (rafId) {
        cancelAnimationFrame(rafId);
        rafId = 0;
      }
      lastTime = 0;
      velocity = 0;
    },
  };
}

/* ---------- Haptics & Telegram Theme ---------- */

function hapticImpact(style = "light") {
  try { tg?.HapticFeedback?.impactOccurred(style); } catch (_) {}
}

function hapticSelect() {
  try { tg?.HapticFeedback?.selectionChanged(); } catch (_) {}
}

function hapticNotify(kind = "success") {
  try { tg?.HapticFeedback?.notificationOccurred(kind); } catch (_) {}
}

function syncTelegramTheme() {
  const scheme = tg?.colorScheme;
  if (scheme === "dark" || scheme === "light") {
    document.documentElement.dataset.theme = scheme;
  } else {
    delete document.documentElement.dataset.theme;
  }
  try {
    const bg = getComputedStyle(document.documentElement).getPropertyValue("--bg").trim();
    if (bg && tg?.setBackgroundColor) tg.setBackgroundColor(bg);
    if (bg && tg?.setHeaderColor) tg.setHeaderColor(bg);
  } catch (_) {}
}

/* ---------- i18n ---------- */

function getSavedLang() {
  try {
    const saved = localStorage.getItem("tgbot_lang");
    return saved === "zh" || saved === "en" ? saved : "";
  } catch (_) {
    return "";
  }
}

function saveLang(lang) {
  try {
    localStorage.setItem("tgbot_lang", lang);
  } catch (_) {}
}

function detectLang(tgLang) {
  const saved = getSavedLang();
  if (saved) return saved;
  const raw = tgLang || tg?.initDataUnsafe?.user?.language_code || navigator.language || "en";
  return String(raw).toLowerCase().startsWith("zh") ? "zh" : "en";
}

function t(key, vars) {
  const table = I18N[state.lang] || I18N.en;
  let text = table[key] ?? I18N.en[key] ?? key;
  if (vars) {
    for (const [k, v] of Object.entries(vars)) {
      text = text.replaceAll("{" + k + "}", String(v));
    }
  }
  return text;
}

/* ---------- State ---------- */

const state = {
  lang: "en",
  liveState: "connecting",
  activeView: "overview",
  token: "",
  botId: "",
  homeBotId: "",
  isManager: false,
  overview: null,
  models: [],
  usagePeriod: "week",
  usageDays: [],
  configTab: "memory",
  currentDir: "",
  previewPath: "",
  editingSkill: "",
  editingGlobalSkill: "",
  skillDoc: null,
  globalSkillDoc: null,
  skillsCache: [],
  skillFilter: "all",
  skillFileCtx: null,
  mcpScope: "bot",
  editingMcpName: "",
  mcpCache: [],
  globalMcpCache: [],
  allBots: [],
  selectedWeekdays: new Set(["Mon", "Wed", "Fri"]),
  activity: [],
  eventSource: null,
};

const MCP_PRESETS = [
  { name: "filesystem", transport: "stdio", command: "npx", args: ["-y", "@modelcontextprotocol/server-filesystem", "."], env: {} },
  { name: "github", transport: "stdio", command: "npx", args: ["-y", "@modelcontextprotocol/server-github"], env: { GITHUB_PERSONAL_ACCESS_TOKEN: "@env:GITHUB_TOKEN" } },
  { name: "playwright", transport: "stdio", command: "npx", args: ["-y", "@playwright/mcp@latest"], env: {} },
  { name: "context7", transport: "stdio", command: "npx", args: ["-y", "@upstash/context7-mcp@latest"], env: {} },
  { name: "fetch", transport: "stdio", command: "uvx", args: ["mcp-server-fetch"], env: {} },
];

function parseShellArgs(input) {
  const args = [];
  let cur = "";
  let quote = "";
  let esc = false;
  let inToken = false;
  for (let i = 0; i < input.length; i++) {
    const ch = input[i];
    if (esc) {
      cur += ch;
      esc = false;
      inToken = true;
      continue;
    }
    if (ch === "\\" && quote !== "'") {
      esc = true;
      inToken = true;
      continue;
    }
    if (quote) {
      if (ch === quote) quote = "";
      else cur += ch;
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      inToken = true;
      continue;
    }
    if (/\s/.test(ch)) {
      if (inToken) {
        args.push(cur);
        cur = "";
        inToken = false;
      }
      continue;
    }
    cur += ch;
    inToken = true;
  }
  if (inToken) args.push(cur);
  return args;
}

function formatShellArgs(args) {
  return (args || []).map((a) => {
    const s = String(a);
    if (s === "" || /[\s"'\\]/.test(s)) {
      return '"' + s.replace(/\\/g, "\\\\").replace(/"/g, '\\"') + '"';
    }
    return s;
  }).join(" ");
}

function parseKVLines(raw) {
  const map = {};
  if (!raw) return map;
  for (const line of raw.split("\n")) {
    const trimmed = line.trim();
    if (!trimmed) continue;
    const idx = trimmed.indexOf("=");
    if (idx > 0) map[trimmed.slice(0, idx).trim()] = trimmed.slice(idx + 1).trim();
  }
  return map;
}

function formatKVLines(obj) {
  if (!obj) return "";
  return Object.entries(obj).map(([k, v]) => k + "=" + v).join("\n");
}

/* ---------- Spring UI Controllers ---------- */

const segControllers = [];
let tabIndicatorCtrl = null;
let viewSpring = null;
let viewFadeSpring = null;
let toastSpring = null;
let toastTimer = null;
let activeSheet = null;
const sheets = {};

function createSlidingIndicator(container, thumbSelector, activeSelector, opts = {}) {
  const thumb = container?.querySelector(thumbSelector);
  if (!container || !thumb) return { sync() {} };
  const xSpring = createSpring(0, { dampingRatio: 1.0, response: opts.response ?? 0.28, precision: 0.2 }, (v) => {
    thumb.style.transform = "translate3d(" + v.toFixed(2) + "px, 0, 0)";
  });
  const wSpring = createSpring(0, { dampingRatio: 1.0, response: opts.response ?? 0.28, precision: 0.2 }, (v) => {
    thumb.style.width = Math.max(0, v).toFixed(2) + "px";
  });
  let initialized = false;

  function sync(immediate = false) {
    const active = container.querySelector(activeSelector);
    if (!active || active.offsetWidth === 0) {
      thumb.style.opacity = "0";
      return;
    }
    thumb.style.opacity = "1";
    const x = active.offsetLeft;
    const w = active.offsetWidth;
    if (immediate || !initialized) {
      xSpring.snap(x);
      wSpring.snap(w);
      initialized = true;
    } else {
      xSpring.setTarget(x);
      wSpring.setTarget(w);
    }
  }

  if (typeof ResizeObserver !== "undefined") {
    new ResizeObserver(() => sync(true)).observe(container);
  }
  return { sync };
}

function createBottomSheet(id, onClose) {
  const sheet = document.getElementById(id);
  const backdrop = document.getElementById("sheet-backdrop");
  const appEl = document.getElementById("app");
  const header = sheet.querySelector(".sheet-header");
  let isOpen = false;
  let sheetHeight = 420;
  let dragActive = false;
  let grabOffset = 0;
  let samples = [];

  const ySpring = createSpring(
    0,
    { dampingRatio: 0.92, response: 0.34, precision: 0.4 },
    (y) => {
      sheet.style.transform = "translate3d(0, " + y.toFixed(2) + "px, 0)";
      const ratio = Math.max(0, Math.min(1, 1 - y / Math.max(1, sheetHeight)));
      backdrop.style.opacity = ratio.toFixed(3);
    },
    (y) => {
      if (!isOpen && y >= sheetHeight - 1) {
        sheet.classList.add("hidden");
        if (!activeSheet) {
          backdrop.classList.add("hidden");
          appEl.classList.remove("sheet-open");
        }
      }
    }
  );

  function measure() {
    sheetHeight = Math.max(240, sheet.getBoundingClientRect().height || 420);
  }

  function updateBackButton(show) {
    try {
      if (!tg?.BackButton) return;
      if (show) tg.BackButton.show();
      else tg.BackButton.hide();
    } catch (_) {}
  }

  function open() {
    if (activeSheet && activeSheet !== api) {
      activeSheet.close(0, true);
    }
    activeSheet = api;
    isOpen = true;
    backdrop.classList.remove("hidden");
    sheet.classList.remove("hidden");
    appEl.classList.add("sheet-open");
    measure();
    ySpring.snap(sheetHeight);
    requestAnimationFrame(() => {
      if (!isOpen) return;
      measure();
      ySpring.setTarget(0, { dampingRatio: 0.92, response: 0.34, velocity: 0 });
    });
    updateBackButton(true);
  }

  function close(releaseVelocity = 0, immediate = false) {
    if (!isOpen && sheet.classList.contains("hidden")) return;
    isOpen = false;
    if (activeSheet === api) {
      activeSheet = null;
      updateBackButton(false);
    }
    if (immediate) {
      ySpring.stop();
      sheet.classList.add("hidden");
      if (!activeSheet) {
        backdrop.classList.add("hidden");
        appEl.classList.remove("sheet-open");
      }
      if (onClose) onClose();
      return;
    }
    measure();
    ySpring.setTarget(sheetHeight, { dampingRatio: 1.0, response: 0.25, velocity: releaseVelocity });
    if (onClose) onClose();
  }

  function pushSample(y) {
    const now = performance.now();
    samples.push({ y, t: now });
    const cutoff = now - 100;
    while (samples.length > 2 && samples[0].t < cutoff) samples.shift();
  }

  function calcVelocity() {
    if (samples.length < 2) return 0;
    const first = samples[0];
    const last = samples[samples.length - 1];
    const dt = (last.t - first.t) / 1000;
    if (dt <= 0.001) return 0;
    return (last.y - first.y) / dt;
  }

  header.addEventListener("pointerdown", (e) => {
    if (e.target.closest("button, input, select, textarea")) return;
    ySpring.stop();
    measure();
    dragActive = true;
    const rect = sheet.getBoundingClientRect();
    const currentY = Math.max(0, ySpring.value);
    grabOffset = e.clientY - rect.top;
    samples = [];
    pushSample(currentY);
    try { header.setPointerCapture(e.pointerId); } catch (_) {}
  });

  header.addEventListener("pointermove", (e) => {
    if (!dragActive) return;
    const rawY = e.clientY - (window.innerHeight - sheetHeight) - grabOffset;
    const nextY = rawY < 0 ? rubberband(rawY, sheetHeight, 0.55) : rawY;
    ySpring.snap(nextY);
    pushSample(nextY);
  });

  function finishDrag(e) {
    if (!dragActive) return;
    dragActive = false;
    try { header.releasePointerCapture(e.pointerId); } catch (_) {}
    const currentY = ySpring.value;
    const vel = calcVelocity();
    const projected = currentY + project(vel, 0.998);
    if (projected > sheetHeight * 0.32 || vel > 900) {
      hapticImpact("light");
      close(Math.max(0, vel));
    } else {
      ySpring.setTarget(0, { dampingRatio: 0.82, response: 0.32, velocity: vel });
    }
  }

  header.addEventListener("pointerup", finishDrag);
  header.addEventListener("pointercancel", finishDrag);

  const api = { open, close, el: sheet };
  return api;
}

function initMotionControllers() {
  segControllers.length = 0;
  segControllers.push(createSlidingIndicator(document.getElementById("usage-periods"), ".seg-thumb", ".seg-btn.active", { response: 0.26 }));
  segControllers.push(createSlidingIndicator(document.getElementById("config-tabs"), ".seg-thumb", ".seg-btn.active", { response: 0.26 }));
  tabIndicatorCtrl = createSlidingIndicator(document.querySelector(".tabbar"), ".tab-indicator", ".tab-btn.active", { response: 0.3 });

  sheets.schedule = createBottomSheet("sheet-schedule");
  sheets.file = createBottomSheet("sheet-file");
  sheets.skill = createBottomSheet("sheet-skill");
  sheets.globalSkill = createBottomSheet("sheet-global-skill");
  sheets.skillFile = createBottomSheet("sheet-skill-file");
  sheets.mcp = createBottomSheet("sheet-mcp");
  sheets.mcpImport = createBottomSheet("sheet-mcp-import");
  sheets.search = createBottomSheet("sheet-search");
  sheets.history = createBottomSheet("sheet-history");
  sheets.prompt = createBottomSheet("sheet-prompt");
  sheets.webhook = createBottomSheet("sheet-webhook");

  document.getElementById("sheet-backdrop").addEventListener("click", () => {
    if (activeSheet) activeSheet.close();
  });
  document.addEventListener("keydown", (e) => {
    if (e.key === "Escape" && activeSheet) activeSheet.close();
  });
  try {
    tg?.BackButton?.onClick(() => {
      if (activeSheet) activeSheet.close();
    });
  } catch (_) {}

  const toastNode = document.getElementById("toast");
  toastSpring = createSpring(
    0,
    { dampingRatio: 1.0, response: 0.28, precision: 0.005 },
    (p) => {
      const ty = -18 + p * 18;
      const sc = 0.94 + p * 0.06;
      toastNode.style.opacity = Math.max(0, Math.min(1, p)).toFixed(3);
      toastNode.style.transform = "translate3d(-50%, " + ty.toFixed(2) + "px, 0) scale(" + sc.toFixed(3) + ")";
    },
    (p) => {
      if (p <= 0.01) toastNode.classList.add("hidden");
    }
  );
  toastSpring.snap(0);
}

/* ---------- DOM Helpers ---------- */

function el(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined && text !== null) node.textContent = String(text);
  return node;
}

function makeChevron() {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "2.2");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  svg.setAttribute("class", "chevron");
  svg.setAttribute("aria-hidden", "true");
  const poly = document.createElementNS(ns, "polyline");
  poly.setAttribute("points", "9 18 15 12 9 6");
  svg.appendChild(poly);
  return svg;
}

function clear(node) {
  while (node.firstChild) node.removeChild(node.firstChild);
}

function toast(message, isError = false) {
  const node = document.getElementById("toast");
  node.textContent = message;
  node.className = isError ? "toast toast-error" : "toast toast-ok";
  node.classList.remove("hidden");
  if (isError) hapticNotify("error");
  if (toastSpring) {
    toastSpring.setTarget(1, { dampingRatio: 1.0, response: 0.28 });
  } else {
    node.style.opacity = "1";
  }
  if (toastTimer) clearTimeout(toastTimer);
  toastTimer = setTimeout(() => {
    if (toastSpring) toastSpring.setTarget(0, { dampingRatio: 1.0, response: 0.22 });
    else node.classList.add("hidden");
  }, 2400);
}

function showGate(message) {
  document.getElementById("gate-message").textContent = message;
  document.getElementById("gate").classList.remove("hidden");
  document.getElementById("app").classList.add("hidden");
}

function renderLiveBadge() {
  const indicator = document.getElementById("live-indicator");
  if (!indicator) return;
  if (state.liveState === "live") {
    indicator.textContent = t("live.live");
    indicator.className = "badge badge-ok";
  } else if (state.liveState === "offline") {
    indicator.textContent = t("live.offline");
    indicator.className = "badge badge-warn";
  } else {
    indicator.textContent = t("live.connecting");
    indicator.className = "badge badge-muted";
  }
}

function renderWeekdayPicker() {
  const picker = document.getElementById("weekday-picker");
  if (!picker) return;
  clear(picker);
  for (const day of WEEKDAYS) {
    const p = el("button", "pill" + (state.selectedWeekdays.has(day) ? " active" : ""), t("day." + day));
    p.type = "button";
    p.addEventListener("click", () => {
      hapticSelect();
      if (state.selectedWeekdays.has(day)) state.selectedWeekdays.delete(day);
      else state.selectedWeekdays.add(day);
      p.classList.toggle("active", state.selectedWeekdays.has(day));
    });
    picker.appendChild(p);
  }
}

function syncSchFields() {
  const typeNode = document.getElementById("sch-type");
  const kindNode = document.getElementById("sch-kind");
  if (!typeNode || !kindNode) return;
  const tp = typeNode.value;
  document.getElementById("sch-weekly-days").classList.toggle("hidden", tp !== "weekly");
  document.getElementById("sch-time-field").classList.toggle("hidden", tp !== "daily" && tp !== "weekly");
  document.getElementById("sch-once-field").classList.toggle("hidden", tp !== "once");
  document.getElementById("sch-interval-field").classList.toggle("hidden", tp !== "interval");
  document.getElementById("sch-payload-label").textContent = kindNode.value === "reminder" ? t("label.reminderText") : t("label.agentPrompt");
  const agentOpts = document.getElementById("sch-agent-options");
  if (agentOpts) agentOpts.classList.toggle("hidden", kindNode.value !== "agent_turn");
}

function applyI18n() {
  document.documentElement.lang = state.lang === "zh" ? "zh-CN" : "en";
  document.title = t("app.title");
  document.querySelectorAll("[data-i18n]").forEach((node) => {
    node.textContent = t(node.dataset.i18n);
  });
  document.querySelectorAll("[data-i18n-placeholder]").forEach((node) => {
    node.setAttribute("placeholder", t(node.dataset.i18nPlaceholder));
  });
  document.querySelectorAll("[data-i18n-aria]").forEach((node) => {
    node.setAttribute("aria-label", t(node.dataset.i18nAria));
  });
  const langBtn = document.getElementById("lang-btn");
  if (langBtn) langBtn.textContent = state.lang === "zh" ? "EN" : "中文";
  renderLiveBadge();
  syncSchFields();
  renderWeekdayPicker();
  renderSkillFilters();
  if (state.overview) renderOverview();
  renderActivity();
  renderModelList();
  if (state.configTab === "skills" && state.skillsCache.length) renderSkillsList();
  if (state.configTab === "mcp" && state.mcpCache.length) renderMCPCardList(document.getElementById("mcp-list"), state.mcpCache, false);
  requestAnimationFrame(() => {
    segControllers.forEach((c) => c.sync(true));
    if (tabIndicatorCtrl) tabIndicatorCtrl.sync(true);
  });
}

/* ---------- API & Formatters ---------- */

async function api(method, path, body) {
  const headers = { Authorization: "Bearer " + state.token };
  const opts = { method, headers };
  if (body !== undefined) {
    headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  const resp = await fetch(path, opts);
  const data = await resp.json().catch(() => ({}));
  if (!resp.ok) {
    throw new Error(data.error || t("toast.reqFailed", { status: resp.status }));
  }
  return data;
}

function botPath(suffix) {
  return "/api/bots/" + encodeURIComponent(state.botId) + suffix;
}

function fmtBytes(n) {
  if (n < 1024) return n + " B";
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + " KB";
  return (n / (1024 * 1024)).toFixed(1) + " MB";
}

function fmtTime(iso) {
  if (!iso) return "-";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toISOString().replace("T", " ").slice(0, 16) + " UTC";
}

function pushActivity(text) {
  const stamp = new Date().toTimeString().slice(0, 8);
  state.activity.unshift("[" + stamp + "] " + text);
  if (state.activity.length > 20) state.activity.length = 20;
  renderActivity();
}

function renderActivity() {
  const box = document.getElementById("activity-log");
  if (!box) return;
  clear(box);
  if (state.activity.length === 0) {
    box.appendChild(el("div", "empty", t("activity.empty")));
    return;
  }
  for (const line of state.activity) {
    box.appendChild(el("div", "activity-row", line));
  }
}

/* ---------- SSE ---------- */

function connectSSE() {
  if (state.eventSource) {
    state.eventSource.close();
    state.eventSource = null;
  }
  state.liveState = "connecting";
  renderLiveBadge();
  const url = botPath("/events") + "?token=" + encodeURIComponent(state.token);
  const es = new EventSource(url);
  state.eventSource = es;

  es.addEventListener("snapshot", (ev) => {
    state.liveState = "live";
    renderLiveBadge();
    try {
      state.overview = JSON.parse(ev.data);
      renderOverview();
    } catch (_) {}
  });
  es.addEventListener("update", (ev) => {
    try {
      const data = JSON.parse(ev.data);
      if (data.type === "turn_start") {
        pushActivity(t("activity.turnStart", { id: data.jobId }));
        refreshOverview();
        refreshQueue();
      } else if (data.type === "tool") {
        pushActivity(t("activity.tool", { tool: data.tool || data.action || t("status.working"), steps: data.steps || 0 }));
        if (state.overview) {
          state.overview.activeAction = data.action || data.tool || t("status.working");
          state.overview.activeSteps = data.steps || state.overview.activeSteps;
          state.overview.activeElapsedSec = data.elapsedSec || state.overview.activeElapsedSec;
          renderOverview();
        }
      } else if (data.type === "tool_done") {
        pushActivity(t(data.failed ? "activity.toolFailed" : "activity.toolDone", { tool: data.tool || "tool" }));
      } else if (data.type === "turn_end") {
        pushActivity(t("activity.turnEnd", { status: data.status || t("activity.finished"), extra: data.message ? " - " + data.message : "" }));
        refreshOverview();
        refreshQueue();
      } else if (data.type === "queue_update") {
        if (data.message) pushActivity(data.message);
        refreshOverview();
        refreshQueue();
      } else if (data.type === "schedule_update") {
        pushActivity(t("activity.scheduleUpdate", { extra: data.message ? ": " + data.message : "" }));
        refreshOverview();
      }
    } catch (_) {}
  });
  es.onerror = () => {
    state.liveState = "offline";
    renderLiveBadge();
  };
}

/* ---------- Views Rendering ---------- */

function renderOverview() {
  const ov = state.overview;
  if (!ov) return;
  document.getElementById("bot-title").textContent = ov.name || ov.id;
  const dot = document.getElementById("status-dot");
  const activeTitle = document.getElementById("active-title");
  const activeMeta = document.getElementById("active-meta");
  const stopBtn = document.getElementById("stop-btn");

  if (ov.activeJobId > 0) {
    dot.className = "dot dot-running";
    activeTitle.textContent = t("status.running", { id: ov.activeJobId });
    activeMeta.textContent = t("status.runningMeta", {
      action: ov.activeAction || t("status.working"),
      steps: ov.activeSteps || 0,
      sec: ov.activeElapsedSec || 0,
    });
    stopBtn.classList.remove("hidden");
  } else {
    dot.className = "dot dot-idle";
    activeTitle.textContent = t("status.idle");
    activeMeta.textContent = t("status.ready");
    stopBtn.classList.add("hidden");
  }

  document.getElementById("ov-provider").textContent = ov.providerDisplay || ov.provider;
  document.getElementById("ov-model").textContent = ov.model || t("status.default");
  document.getElementById("ov-queue").textContent = ov.queuedCount || 0;
  document.getElementById("ov-schedules").textContent = ov.enabledSchedules || 0;
  document.getElementById("ov-timeout").textContent = ov.turnTimeout || "-";
  document.getElementById("ov-timezone").textContent = ov.timezone || "UTC";

  const autoBtn = document.getElementById("toggle-auto-memory-btn");
  if (autoBtn) {
    autoBtn.textContent = ov.autoMemory ? t("btn.on") : t("btn.off");
    autoBtn.className = "btn btn-sm " + (ov.autoMemory ? "btn-primary" : "btn-ghost");
  }
  const voiceBtn = document.getElementById("toggle-voice-reply-btn");
  const voiceSub = document.getElementById("voice-reply-sub");
  if (voiceBtn) {
    voiceBtn.disabled = !ov.ttsAvailable;
    voiceBtn.textContent = ov.voiceReply ? t("btn.on") : t("btn.off");
    voiceBtn.className = "btn btn-sm " + (ov.voiceReply ? "btn-primary" : "btn-ghost");
  }
  if (voiceSub) {
    voiceSub.textContent = ov.ttsAvailable
      ? t("setting.voiceReplySub") + (ov.ttsProvider ? " (" + ov.ttsProvider + ")" : "")
      : t("setting.ttsUnavailable");
  }
  const summaryBtn = document.getElementById("toggle-turn-summary-btn");
  if (summaryBtn) {
    summaryBtn.textContent = ov.turnSummary ? t("btn.on") : t("btn.off");
    summaryBtn.className = "btn btn-sm " + (ov.turnSummary ? "btn-primary" : "btn-ghost");
  }
  const chatLangSel = document.getElementById("chat-lang-select");
  if (chatLangSel && ov.chatLang) {
    chatLangSel.value = ov.chatLang;
  }

  const provList = document.getElementById("provider-list");
  clear(provList);
  for (const name of (ov.installedProviders || [])) {
    const pill = el("button", "pill" + (ov.provider === name ? " active" : ""), name);
    pill.type = "button";
    pill.addEventListener("click", () => switchProvider(name, ""));
    provList.appendChild(pill);
  }
  for (const acct of (ov.antigravityAccounts || [])) {
    const active = ov.provider === "antigravity" && (ov.accountId || "") === (acct.id || "");
    const pill = el("button", "pill" + (active ? " active" : ""), "agy - " + acct.name);
    pill.type = "button";
    pill.addEventListener("click", () => switchProvider("antigravity", acct.id || ""));
    provList.appendChild(pill);
  }
}

async function refreshOverview() {
  try {
    state.overview = await api("GET", botPath("/overview"));
    renderOverview();
  } catch (err) {
    toast(err.message, true);
  }
}

async function switchProvider(provider, accountId) {
  hapticSelect();
  try {
    const res = await api("POST", botPath("/provider"), { provider, accountId });
    state.overview = res.overview;
    state.models = [];
    document.getElementById("model-list").classList.add("hidden");
    renderOverview();
    hapticNotify("success");
    toast(res.message || t("toast.providerUpdated"));
  } catch (err) {
    toast(err.message, true);
  }
}

async function loadModels() {
  const btn = document.getElementById("load-models-btn");
  btn.disabled = true;
  btn.textContent = t("btn.loading");
  try {
    const res = await api("GET", botPath("/models"));
    state.models = res.models || [];
    renderModelList();
    if (state.models.length === 0) toast(t("toast.noModels"));
  } catch (err) {
    toast(err.message, true);
  } finally {
    btn.disabled = false;
    btn.textContent = t("btn.catalog");
  }
}

function renderModelList() {
  const box = document.getElementById("model-list");
  if (!box) return;
  clear(box);
  const query = document.getElementById("model-search").value.trim().toLowerCase();
  const filtered = state.models.filter((m) =>
    !query || (m.ID || "").toLowerCase().includes(query) || (m.Name || "").toLowerCase().includes(query)
  );
  if (filtered.length === 0) {
    box.classList.add("hidden");
    return;
  }
  box.classList.remove("hidden");
  for (const m of filtered.slice(0, 60)) {
    const item = el("div", "list-item clickable");
    const main = el("div", "list-item-main");
    main.appendChild(el("div", "list-item-title", m.Name || m.ID));
    main.appendChild(el("div", "list-item-sub mono", m.ID));
    item.appendChild(main);
    if (state.overview && state.overview.model === m.ID) {
      item.appendChild(el("span", "badge badge-ok", t("badge.active")));
    }
    item.addEventListener("click", () => setModel(m.ID));
    box.appendChild(item);
  }
}

async function setModel(model) {
  hapticImpact("light");
  try {
    const res = await api("POST", botPath("/model"), { model });
    state.overview = res.overview;
    renderOverview();
    renderModelList();
    hapticNotify("success");
    toast(model ? t("toast.modelSet", { model }) : t("toast.modelDefault"));
  } catch (err) {
    toast(err.message, true);
  }
}

async function refreshQueue() {
  try {
    const data = await api("GET", botPath("/queue"));
    const qBox = document.getElementById("queue-list");
    const oBox = document.getElementById("outbox-list");
    const retryBtn = document.getElementById("retry-outbox-btn");
    clear(qBox);
    clear(oBox);

    const queued = data.queued || [];
    if (queued.length === 0) {
      qBox.appendChild(el("div", "empty", t("empty.queue")));
    } else {
      for (const job of queued) {
        const row = el("div", "list-item");
        const main = el("div", "list-item-main");
        main.appendChild(el("div", "list-item-title", "#" + job.id + " - " + (job.source === "schedule" ? t("queue.scheduleTag") : "") + job.text));
        main.appendChild(el("div", "list-item-sub mono", fmtTime(job.createdAt)));
        const btn = el("button", "btn btn-danger-outline btn-sm", t("btn.cancel"));
        btn.type = "button";
        btn.addEventListener("click", async () => {
          hapticImpact("light");
          try {
            await api("POST", botPath("/queue/" + job.id + "/cancel"));
            toast(t("toast.cancelledJob", { id: job.id }));
            refreshQueue();
            refreshOverview();
          } catch (err) {
            toast(err.message, true);
          }
        });
        row.appendChild(main);
        row.appendChild(btn);
        qBox.appendChild(row);
      }
    }

    const undelivered = data.undelivered || [];
    if (undelivered.length === 0) {
      retryBtn.classList.add("hidden");
    } else {
      retryBtn.classList.remove("hidden");
      for (const job of undelivered) {
        const row = el("div", "list-item");
        const main = el("div", "list-item-main");
        main.appendChild(el("div", "list-item-title", t("queue.outboxTitle", { id: job.id, attempts: job.deliveryAttempts })));
        main.appendChild(el("div", "list-item-sub", job.deliveryError || t("queue.pendingDelivery")));
        row.appendChild(main);
        oBox.appendChild(row);
      }
    }
  } catch (err) {
    toast(err.message, true);
  }
}

async function refreshSchedules() {
  try {
    const data = await api("GET", botPath("/schedules"));
    const box = document.getElementById("schedule-list");
    clear(box);
    const list = data.schedules || [];
    if (list.length === 0) {
      box.appendChild(el("div", "empty", t("empty.schedules")));
    } else {
      for (const task of list) {
        const id = task.id || task.ID;
        const name = task.name || task.Name;
        const kind = task.kind || task.Kind;
        const enabled = task.enabled !== undefined ? task.enabled : task.Enabled;
        const sKind = task.scheduleKind || task.ScheduleKind;
        const sSpec = task.scheduleSpec || task.ScheduleSpec;
        const tz = task.timezone || task.Timezone;
        const nextRunAt = task.nextRunAt || task.NextRunAt;

        const card = el("div", "list-item list-item-col");
        const top = el("div", "row gap-sm");
        const main = el("div", "list-item-main");
        main.appendChild(el("div", "list-item-title", name));
        main.appendChild(el("div", "list-item-sub mono", sKind + ": " + sSpec + " (" + tz + ")"));
        top.appendChild(main);
        top.appendChild(el("span", enabled ? "badge badge-ok" : "badge badge-muted", t(enabled ? "badge.active" : "badge.paused")));
        card.appendChild(top);

        const tags = el("div", "tag-row mt-sm");
        if (task.model) tags.appendChild(el("span", "badge badge-muted mono", task.model));
        if (task.isolatedSession) tags.appendChild(el("span", "badge badge-muted", t("badge.isolated")));
        if (task.precheckCmd) tags.appendChild(el("span", "badge badge-muted", t("badge.precheck")));
        if (task.silentIfEmpty) tags.appendChild(el("span", "badge badge-muted", t("badge.silent")));
        if (task.consecutiveFailures >= 3) tags.appendChild(el("span", "badge badge-warn", t("badge.backoff", { n: task.consecutiveFailures })));
        if (tags.childNodes.length > 0) card.appendChild(tags);

        card.appendChild(el("div", "muted small mono mt-sm", t("sch.next", {
          kind: t(kind === "reminder" ? "opt.reminder" : "opt.agentTask"),
          time: fmtTime(nextRunAt),
        })));
        const actions = el("div", "row gap-sm mt-sm");
        const runNowBtn = el("button", "btn btn-tinted btn-sm", t("btn.runNow"));
        runNowBtn.type = "button";
        runNowBtn.addEventListener("click", async () => {
          hapticImpact("light");
          try {
            await api("POST", botPath("/schedules/" + encodeURIComponent(id) + "/run"));
            hapticNotify("success");
            toast(t("toast.runTriggered"));
            refreshSchedules();
            refreshOverview();
          } catch (err) {
            toast(err.message, true);
          }
        });
        const toggleBtn = el("button", "btn btn-ghost btn-sm", t(enabled ? "btn.pause" : "btn.resume"));
        toggleBtn.type = "button";
        toggleBtn.addEventListener("click", async () => {
          hapticImpact("light");
          try {
            await api("POST", botPath("/schedules/" + encodeURIComponent(id) + (enabled ? "/pause" : "/resume")));
            toast(t(enabled ? "toast.paused" : "toast.resumed"));
            refreshSchedules();
            refreshOverview();
          } catch (err) {
            toast(err.message, true);
          }
        });

        const runsWrap = el("div", "list inset-list mt-sm hidden");
        const runsBtn = el("button", "btn btn-ghost btn-sm", t("btn.runs"));
        runsBtn.type = "button";
        runsBtn.addEventListener("click", async () => {
          if (!runsWrap.classList.contains("hidden")) {
            runsWrap.classList.add("hidden");
            return;
          }
          try {
            const res = await api("GET", botPath("/schedules/" + encodeURIComponent(id) + "/runs"));
            clear(runsWrap);
            const runs = res.runs || [];
            if (runs.length === 0) {
              runsWrap.appendChild(el("div", "empty", t("empty.runs")));
            } else {
              for (const run of runs.slice(0, 10)) {
                const rStatus = run.status || run.Status;
                const rSched = run.scheduledAt || run.ScheduledAt;
                const rErr = run.error || run.Error;
                const rId = run.id || run.ID;
                const r = el("div", "list-item");
                const info = el("span", "flex-1 mono small", rStatus + " - " + fmtTime(rSched) + (rErr ? " (" + rErr + ")" : ""));
                r.appendChild(info);
                if (rStatus === "queued" || rStatus === "running") {
                  const cBtn = el("button", "btn btn-danger-outline btn-sm", t("btn.cancel"));
                  cBtn.type = "button";
                  cBtn.addEventListener("click", async () => {
                    await api("POST", botPath("/schedules/runs/" + encodeURIComponent(rId) + "/cancel"));
                    toast(t("toast.cancelRequested"));
                    runsWrap.classList.add("hidden");
                  });
                  r.appendChild(cBtn);
                }
                runsWrap.appendChild(r);
              }
            }
            runsWrap.classList.remove("hidden");
          } catch (err) {
            toast(err.message, true);
          }
        });

        const delBtn = el("button", "btn btn-danger-outline btn-sm", t("btn.delete"));
        delBtn.type = "button";
        delBtn.addEventListener("click", async () => {
          if (!confirm(t("confirm.deleteSchedule", { name }))) return;
          hapticImpact("light");
          try {
            await api("DELETE", botPath("/schedules/" + encodeURIComponent(id)));
            toast(t("toast.deleted"));
            refreshSchedules();
            refreshOverview();
          } catch (err) {
            toast(err.message, true);
          }
        });

        actions.appendChild(runNowBtn);
        actions.appendChild(toggleBtn);
        actions.appendChild(runsBtn);
        actions.appendChild(delBtn);
        card.appendChild(actions);
        card.appendChild(runsWrap);
        box.appendChild(card);
      }
    }
    await refreshWebhooks();
  } catch (err) {
    toast(err.message, true);
  }
}

async function refreshWebhooks() {
  const box = document.getElementById("webhook-list");
  if (!box) return;
  try {
    const data = await api("GET", botPath("/webhooks"));
    clear(box);
    const list = data.webhooks || [];
    if (list.length === 0) {
      box.appendChild(el("div", "empty", t("empty.webhooks")));
      return;
    }
    for (const hook of list) {
      const row = el("div", "list-item");
      const main = el("div", "list-item-main");
      main.appendChild(el("div", "list-item-title", hook.name));
      main.appendChild(el("div", "list-item-sub mono", "/api/webhooks/" + state.botId + "/" + hook.id + " (" + (hook.triggerCount || 0) + ")"));
      const del = el("button", "btn btn-danger-outline btn-sm", t("btn.delete"));
      del.type = "button";
      del.addEventListener("click", async () => {
        if (!confirm(t("confirm.deleteWebhook", { name: hook.name }))) return;
        await api("DELETE", botPath("/webhooks/" + encodeURIComponent(hook.id)));
        toast(t("toast.deleted"));
        refreshWebhooks();
      });
      row.appendChild(main);
      row.appendChild(del);
      box.appendChild(row);
    }
  } catch (err) {
    toast(err.message, true);
  }
}

async function refreshUsage() {
  try {
    const data = await api("GET", botPath("/usage?period=" + encodeURIComponent(state.usagePeriod)));
    const total = data.selected?.Total || {};
    document.getElementById("u-turns").textContent = total.Turns || 0;
    document.getElementById("u-input").textContent = (total.InputTokens || 0) + " / " + (total.CachedInputTokens || 0);
    document.getElementById("u-output").textContent = (total.OutputTokens || 0) + " / " + (total.ReasoningTokens || 0);
    document.getElementById("u-cost").textContent = "$" + Number(total.Cost || 0).toFixed(4);

    state.usageDays = data.daily || [];
    renderUsageChart(state.usageDays);
    renderUsageCaps(data.caps);

    const box = document.getElementById("usage-providers");
    clear(box);
    const list = data.selected?.ByProvider || [];
    if (list.length === 0) {
      box.appendChild(el("div", "empty", t("empty.usage")));
    } else {
      for (const p of list) {
        const row = el("div", "list-item");
        const main = el("div", "list-item-main");
        main.appendChild(el("div", "list-item-title", p.Provider));
        main.appendChild(el("div", "list-item-sub mono", t("usage.providerSub", {
          turns: p.Turns || 0,
          input: p.InputTokens || 0,
          output: p.OutputTokens || 0,
        })));
        row.appendChild(main);
        row.appendChild(el("span", "mono small num", "$" + Number(p.Cost || 0).toFixed(4)));
        box.appendChild(row);
      }
    }
  } catch (err) {
    toast(err.message, true);
  }
}

function renderUsageCaps(caps) {
  const card = document.getElementById("usage-caps-card");
  const list = document.getElementById("usage-caps-list");
  const badge = document.getElementById("caps-stops-badge");
  if (!card || !list) return;
  if (!caps || !caps.enabled) {
    card.classList.add("hidden");
    return;
  }
  card.classList.remove("hidden");
  badge.textContent = t("cap.stops", { mode: caps.stops || "unattended" });
  clear(list);
  const items = [
    { label: t("cap.dailyUsd"), used: caps.dailyUsd || 0, limit: caps.dailyUsdLimit || 0, fmt: (v) => "$" + Number(v).toFixed(4) },
    { label: t("cap.monthlyUsd"), used: caps.monthlyUsd || 0, limit: caps.monthlyUsdLimit || 0, fmt: (v) => "$" + Number(v).toFixed(4) },
    { label: t("cap.dailyTokens"), used: caps.dailyTokens || 0, limit: caps.dailyTokensLimit || 0, fmt: (v) => String(v) },
    { label: t("cap.monthlyTokens"), used: caps.monthlyTokens || 0, limit: caps.monthlyTokensLimit || 0, fmt: (v) => String(v) },
  ];
  for (const it of items) {
    if (!it.limit || it.limit <= 0) continue;
    const pct = Math.min(100, (it.used / it.limit) * 100);
    const wrap = el("div", "cap-item");
    const head = el("div", "cap-head");
    head.appendChild(el("span", "", it.label));
    head.appendChild(el("span", "mono num", it.fmt(it.used) + " / " + it.fmt(it.limit)));
    const track = el("div", "cap-track");
    const fill = el("div", "cap-fill" + (pct >= 100 ? " danger" : pct >= 80 ? " warn" : ""));
    fill.style.width = pct.toFixed(1) + "%";
    track.appendChild(fill);
    wrap.appendChild(head);
    wrap.appendChild(track);
    list.appendChild(wrap);
  }
}

function renderUsageChart(days) {
  const wrap = document.getElementById("usage-chart");
  clear(wrap);
  const hover = document.getElementById("chart-hover");
  if (!days.length) {
    wrap.appendChild(el("div", "empty", t("empty.data")));
    return;
  }
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  const w = 360;
  const h = 138;
  svg.setAttribute("viewBox", "0 0 " + w + " " + h);
  const maxTurns = Math.max(1, ...days.map((d) => d.turns || 0));
  const barW = (w - 16) / days.length;
  const bars = [];
  let activeIdx = -1;

  function highlightBar(idx) {
    if (idx < 0 || idx >= days.length || idx === activeIdx) return;
    activeIdx = idx;
    const d = days[idx];
    hover.textContent = t("usage.chartTip", {
      date: d.date,
      turns: d.turns || 0,
      cost: Number(d.cost || 0).toFixed(4),
    });
    bars.forEach((b, i) => {
      const hasVal = (days[i].turns || 0) > 0;
      if (i === idx) {
        b.setAttribute("fill", "var(--accent)");
        b.setAttribute("opacity", "1");
      } else {
        b.setAttribute("fill", hasVal ? "var(--accent)" : "var(--fill-strong)");
        b.setAttribute("opacity", hasVal ? "0.42" : "0.75");
      }
    });
    hapticSelect();
  }

  function resetBars() {
    activeIdx = -1;
    bars.forEach((b, i) => {
      const hasVal = (days[i].turns || 0) > 0;
      b.setAttribute("fill", hasVal ? "var(--accent)" : "var(--fill-strong)");
      b.setAttribute("opacity", hasVal ? "0.9" : "0.75");
    });
  }

  days.forEach((d, idx) => {
    const val = d.turns || 0;
    const bh = Math.max(val > 0 ? 8 : 3, Math.round((val / maxTurns) * 100));
    const rect = document.createElementNS(ns, "rect");
    rect.setAttribute("x", (8 + idx * barW + 3).toFixed(2));
    rect.setAttribute("y", String(114 - bh));
    rect.setAttribute("width", Math.max(5, barW - 6).toFixed(2));
    rect.setAttribute("height", String(bh));
    rect.setAttribute("rx", "4");
    rect.setAttribute("fill", val > 0 ? "var(--accent)" : "var(--fill-strong)");
    rect.setAttribute("opacity", val > 0 ? "0.9" : "0.75");
    bars.push(rect);
    svg.appendChild(rect);
    if (idx === 0 || idx === days.length - 1 || idx === Math.floor(days.length / 2)) {
      const label = document.createElementNS(ns, "text");
      label.setAttribute("x", (8 + idx * barW + barW / 2).toFixed(2));
      label.setAttribute("y", "131");
      label.setAttribute("text-anchor", "middle");
      label.setAttribute("font-size", "9.5");
      label.setAttribute("fill", "var(--muted)");
      label.textContent = d.date.slice(5);
      svg.appendChild(label);
    }
  });

  // 1:1 Pointer scrubbing across bars
  let scrubbing = false;
  function pickIndex(clientX) {
    const rect = svg.getBoundingClientRect();
    const relX = ((clientX - rect.left) / Math.max(1, rect.width)) * w - 8;
    const idx = Math.floor(relX / barW);
    return Math.max(0, Math.min(days.length - 1, idx));
  }

  svg.addEventListener("pointerdown", (e) => {
    scrubbing = true;
    try { svg.setPointerCapture(e.pointerId); } catch (_) {}
    highlightBar(pickIndex(e.clientX));
  });
  svg.addEventListener("pointermove", (e) => {
    if (!scrubbing) return;
    highlightBar(pickIndex(e.clientX));
  });
  function stopScrub(e) {
    if (!scrubbing) return;
    scrubbing = false;
    try { svg.releasePointerCapture(e.pointerId); } catch (_) {}
    resetBars();
  }
  svg.addEventListener("pointerup", stopScrub);
  svg.addEventListener("pointercancel", stopScrub);

  wrap.appendChild(svg);
}

function sourceLabel(src) {
  return src === "global" ? t("source.global") : t("source.bot");
}

function botStateLabel(st) {
  const key = "badge." + st;
  const table = I18N[state.lang] || I18N.en;
  return table[key] || st;
}

const SKILL_FILTERS = ["all", "enabled", "disabled", "global", "bot", "override", "risk"];

function renderSkillFilters() {
  const wrap = document.getElementById("skill-filters");
  if (!wrap) return;
  clear(wrap);
  for (const key of SKILL_FILTERS) {
    const btn = el("button", "pill" + (state.skillFilter === key ? " active" : ""), t("filter." + key));
    btn.type = "button";
    btn.addEventListener("click", () => {
      hapticSelect();
      state.skillFilter = key;
      renderSkillFilters();
      renderSkillsList();
    });
    wrap.appendChild(btn);
  }
}

function renderSkillsList() {
  const box = document.getElementById("skills-list");
  if (!box) return;
  clear(box);
  const query = (document.getElementById("skill-search")?.value || "").trim().toLowerCase();
  const docs = (state.skillsCache || []).filter((doc) => {
    if (query) {
      const hay = (doc.name + " " + (doc.description || "")).toLowerCase();
      if (!hay.includes(query)) return false;
    }
    switch (state.skillFilter) {
      case "enabled": return !doc.disabled;
      case "disabled": return Boolean(doc.disabled);
      case "global": return doc.source === "global";
      case "bot": return doc.source === "bot";
      case "override": return Boolean(doc.overridesGlobal);
      case "risk": return Boolean(doc.warnings?.length);
      default: return true;
    }
  });
  if (docs.length === 0) {
    box.appendChild(el("div", "empty", t("empty.skills")));
    return;
  }
  for (const doc of docs) {
    const row = el("div", "list-item clickable");
    const main = el("div", "list-item-main");
    main.appendChild(el("div", "list-item-title mono", doc.name));
    main.appendChild(el("div", "list-item-sub", doc.description || ""));
    const right = el("div", "row gap-xs wrap");
    if (doc.warnings?.length) {
      right.appendChild(el("span", "badge badge-warn", t("badge.risk", { n: doc.warnings.length })));
    }
    if (doc.overridesGlobal) {
      right.appendChild(el("span", "badge badge-info", t("badge.override")));
    }
    if (doc.disabled) {
      right.appendChild(el("span", "badge badge-muted", t("badge.disabled")));
    }
    right.appendChild(el("span", "badge badge-muted", sourceLabel(doc.source)));
    const toggle = el("button", "btn btn-sm " + (doc.disabled ? "btn-tinted" : "btn-ghost"), t(doc.disabled ? "btn.enable" : "btn.disable"));
    toggle.type = "button";
    toggle.addEventListener("click", async (ev) => {
      ev.stopPropagation();
      hapticSelect();
      try {
        await api("PUT", botPath("/skills/" + encodeURIComponent(doc.name) + "/enabled"), { enabled: Boolean(doc.disabled) });
        refreshConfigPane();
      } catch (err) {
        toast(err.message, true);
      }
    });
    right.appendChild(toggle);
    row.appendChild(main);
    row.appendChild(right);
    row.addEventListener("click", () => openSkillEditor(doc.name));
    box.appendChild(row);
  }
}

function renderCompanionFilesList(box, files, scope, skillName, editable) {
  clear(box);
  if (!files || files.length === 0) {
    box.appendChild(el("div", "empty", t("empty.files")));
    return;
  }
  for (const f of files) {
    const row = el("div", "list-item clickable");
    const main = el("div", "list-item-main");
    main.appendChild(el("div", "list-item-title mono small", f.path));
    row.appendChild(main);
    if (f.binary) {
      row.appendChild(el("span", "badge badge-muted", "bin"));
    }
    row.appendChild(el("span", "muted small num", fmtBytes(f.size || 0)));
    row.appendChild(makeChevron());
    row.addEventListener("click", () => openSkillFileSheet(scope, skillName, f.path, editable, f.binary));
    box.appendChild(row);
  }
}

async function openSkillFileSheet(scope, skillName, relPath, editable, isBinary = false) {
  const pathInput = document.getElementById("skill-file-path");
  const editor = document.getElementById("skill-file-editor");
  const saveBtn = document.getElementById("save-skill-file-btn");
  const delBtn = document.getElementById("delete-skill-file-btn");
  state.skillFileCtx = { scope, skillName, existingPath: relPath || "", editable };
  if (!relPath) {
    document.getElementById("sheet-skill-file-title").textContent = t("btn.addFile");
    pathInput.value = "";
    pathInput.disabled = false;
    editor.value = "";
    editor.readOnly = false;
    saveBtn.classList.remove("hidden");
    delBtn.classList.add("hidden");
    sheets.skillFile.open();
    return;
  }
  const base = scope === "global"
    ? "/api/manager/skills/global/" + encodeURIComponent(skillName)
    : botPath("/skills/" + encodeURIComponent(skillName));
  try {
    const res = await api("GET", base + "/file?path=" + encodeURIComponent(relPath));
    document.getElementById("sheet-skill-file-title").textContent = relPath;
    pathInput.value = relPath;
    pathInput.disabled = true;
    const readOnly = !editable || Boolean(res.binary || isBinary);
    editor.value = res.binary ? t("file.binary", { size: fmtBytes(res.size || 0) }) : (res.content || "");
    editor.readOnly = readOnly;
    saveBtn.classList.toggle("hidden", readOnly);
    delBtn.classList.toggle("hidden", !editable);
    sheets.skillFile.open();
  } catch (err) {
    toast(err.message, true);
  }
}

function renderMCPCardList(box, servers, isGlobal) {
  if (!box) return;
  clear(box);
  if (!servers || servers.length === 0) {
    box.appendChild(el("div", "empty", t("empty.mcp")));
    return;
  }
  for (const srv of servers) {
    const row = el("div", "list-item list-item-col");
    const top = el("div", "row gap-sm");
    const main = el("div", "list-item-main");
    main.appendChild(el("div", "list-item-title mono", srv.name));
    const transport = srv.transport || "stdio";
    let subText = "";
    if (transport === "http" || transport === "sse") {
      subText = srv.url || "";
    } else {
      subText = (srv.command || "") + (srv.args?.length ? " " + srv.args.join(" ") : "");
    }
    const metaParts = [];
    if (srv.health?.toolCount) metaParts.push(t("mcp.metaTools", { n: srv.health.toolCount }));
    if (srv.health?.latencyMs) metaParts.push(t("mcp.metaLatency", { ms: srv.health.latencyMs }));
    if (metaParts.length) subText += (subText ? " - " : "") + metaParts.join(" - ");
    main.appendChild(el("div", "list-item-sub mono", subText));

    const badges = el("div", "row gap-xs wrap");
    badges.appendChild(el("span", "badge badge-muted mono", transport));
    if (!isGlobal) {
      if (srv.overridesGlobal) badges.appendChild(el("span", "badge badge-info", t("badge.override")));
      badges.appendChild(el("span", "badge badge-muted", sourceLabel(srv.source || "bot")));
      if (srv.disabled) badges.appendChild(el("span", "badge badge-muted", t("badge.disabled")));
    } else {
      if (srv.disabledBy?.length) badges.appendChild(el("span", "badge badge-warn", t("badge.disabledBy", { n: srv.disabledBy.length })));
      if (srv.overriddenBy?.length) badges.appendChild(el("span", "badge badge-info", t("badge.overriddenBy", { n: srv.overriddenBy.length })));
    }
    if (srv.health?.isolated) {
      badges.appendChild(el("span", "badge badge-fail", t("badge.mcpIsolated")));
    } else {
      const status = srv.health?.status || "unchecked";
      const badgeCls = status === "healthy" ? "badge-ok" : status === "unchecked" ? "badge-muted" : "badge-fail";
      badges.appendChild(el("span", "badge " + badgeCls, t("badge." + status)));
    }
    top.appendChild(main);
    row.appendChild(top);
    row.appendChild(badges);

    if (srv.envChecks?.length) {
      const envRow = el("div", "tag-row mt-sm");
      for (const chk of srv.envChecks) {
        if (chk.blocked) {
          envRow.appendChild(el("span", "badge badge-fail mono", t("badge.envBlocked", { name: chk.envVar })));
        } else if (chk.present) {
          envRow.appendChild(el("span", "badge badge-ok mono", t("badge.envOk", { name: chk.envVar })));
        } else {
          envRow.appendChild(el("span", "badge badge-warn mono", t("badge.envMissing", { name: chk.envVar })));
        }
      }
      row.appendChild(envRow);
    }

    if (srv.health?.error) {
      row.appendChild(el("div", "muted small mono mt-sm", srv.health.error));
    }

    const toolsPanel = el("div", "mcp-tools-panel hidden");
    const toolsList = srv.health?.tools || [];
    if (toolsList.length > 0) {
      for (const tool of toolsList) {
        const ti = el("div", "mcp-tool-item");
        ti.appendChild(el("div", "mono small", tool.name));
        if (tool.description) ti.appendChild(el("div", "muted small", tool.description));
        toolsPanel.appendChild(ti);
      }
    } else {
      toolsPanel.appendChild(el("div", "muted small", t("empty.tools")));
    }

    const actions = el("div", "row gap-xs wrap mt-sm");
    if (!isGlobal) {
      const toggleBtn = el("button", "btn btn-sm " + (srv.disabled ? "btn-tinted" : "btn-ghost"), t(srv.disabled ? "btn.enable" : "btn.disable"));
      toggleBtn.type = "button";
      toggleBtn.addEventListener("click", async () => {
        hapticSelect();
        try {
          await api("PUT", botPath("/mcp/" + encodeURIComponent(srv.name) + "/enabled"), { enabled: Boolean(srv.disabled) });
          refreshConfigPane();
        } catch (err) { toast(err.message, true); }
      });
      actions.appendChild(toggleBtn);
    }

    const testBtn = el("button", "btn btn-tinted btn-sm", t("btn.test"));
    testBtn.type = "button";
    testBtn.addEventListener("click", async () => {
      hapticImpact("light");
      testBtn.disabled = true;
      try {
        const url = isGlobal
          ? "/api/manager/mcp/global/" + encodeURIComponent(srv.name) + "/test"
          : botPath("/mcp/" + encodeURIComponent(srv.name) + "/test");
        const entry = await api("POST", url);
        toast(t("toast.mcpTested", { status: entry.status || "unchecked" }), entry.status !== "healthy");
        if (isGlobal) refreshSystem();
        else refreshConfigPane();
      } catch (err) {
        toast(err.message, true);
      } finally {
        testBtn.disabled = false;
      }
    });
    actions.appendChild(testBtn);

    if (toolsList.length > 0) {
      const toolsBtn = el("button", "btn btn-ghost btn-sm", t("btn.tools", { n: srv.health.toolCount || toolsList.length }));
      toolsBtn.type = "button";
      toolsBtn.addEventListener("click", () => {
        hapticSelect();
        toolsPanel.classList.toggle("hidden");
      });
      actions.appendChild(toolsBtn);
    }

    const editBtn = el("button", "btn btn-ghost btn-sm", t("btn.edit"));
    editBtn.type = "button";
    editBtn.addEventListener("click", () => {
      hapticImpact("light");
      openMCPSheet(isGlobal ? "global" : "bot", srv);
    });
    actions.appendChild(editBtn);

    if (isGlobal || srv.source === "bot") {
      const delLabel = (!isGlobal && srv.overridesGlobal) ? t("btn.restoreGlobal") : t("btn.delete");
      const delBtn = el("button", "btn btn-danger-outline btn-sm", delLabel);
      delBtn.type = "button";
      delBtn.addEventListener("click", async () => {
        const msg = (!isGlobal && srv.overridesGlobal)
          ? t("confirm.restoreGlobalMcp", { name: srv.name })
          : t("confirm.deleteMcp", { name: srv.name });
        if (!confirm(msg)) return;
        hapticImpact("light");
        try {
          const url = isGlobal
            ? "/api/manager/mcp/global/" + encodeURIComponent(srv.name)
            : botPath("/mcp/" + encodeURIComponent(srv.name));
          await api("DELETE", url);
          toast(t("toast.deletedName", { name: srv.name }));
          if (isGlobal) refreshSystem();
          else refreshConfigPane();
        } catch (err) { toast(err.message, true); }
      });
      actions.appendChild(delBtn);
    }

    row.appendChild(actions);
    row.appendChild(toolsPanel);
    box.appendChild(row);
  }
}

function syncMCPFields() {
  const tp = document.getElementById("mcp-transport").value;
  const isRemote = tp === "http" || tp === "sse";
  document.getElementById("mcp-stdio-fields").classList.toggle("hidden", isRemote);
  document.getElementById("mcp-remote-fields").classList.toggle("hidden", !isRemote);
}

function renderMCPPresets() {
  const wrap = document.getElementById("mcp-presets");
  if (!wrap) return;
  clear(wrap);
  for (const p of MCP_PRESETS) {
    const btn = el("button", "pill", p.name);
    btn.type = "button";
    btn.addEventListener("click", () => {
      hapticSelect();
      document.getElementById("mcp-name").value = p.name;
      document.getElementById("mcp-transport").value = p.transport;
      document.getElementById("mcp-cmd").value = p.command || "";
      document.getElementById("mcp-args").value = formatShellArgs(p.args || []);
      document.getElementById("mcp-env").value = formatKVLines(p.env || {});
      document.getElementById("mcp-url").value = p.url || "";
      document.getElementById("mcp-headers").value = formatKVLines(p.headers || {});
      syncMCPFields();
      toast(t("toast.presetApplied", { name: p.name }));
    });
    wrap.appendChild(btn);
  }
}

function openMCPSheet(scope, srv = null) {
  state.mcpScope = scope;
  state.editingMcpName = srv ? srv.name : "";
  document.getElementById("sheet-mcp-title").textContent = srv ? t("sheet.editMcp") : t("sheet.addMcp");
  document.getElementById("mcp-presets-wrap").classList.toggle("hidden", Boolean(srv));
  document.getElementById("mcp-form").reset();
  if (srv) {
    const tp = srv.transport || "stdio";
    document.getElementById("mcp-name").value = srv.name || "";
    document.getElementById("mcp-transport").value = tp;
    document.getElementById("mcp-cmd").value = srv.command || "";
    document.getElementById("mcp-args").value = formatShellArgs(srv.args || []);
    document.getElementById("mcp-env").value = formatKVLines(srv.env || {});
    document.getElementById("mcp-url").value = srv.url || "";
    document.getElementById("mcp-headers").value = formatKVLines(srv.headers || {});
  } else {
    document.getElementById("mcp-transport").value = "stdio";
  }
  syncMCPFields();
  renderMCPPresets();
  sheets.mcp.open();
}

function openMCPImportSheet(scope) {
  state.mcpScope = scope;
  document.getElementById("mcp-import-form").reset();
  sheets.mcpImport.open();
}

async function refreshConfigPane() {
  if (state.configTab === "memory") {
    const res = await api("GET", botPath("/memory"));
    document.getElementById("memory-editor").value = res.content || "";
  } else if (state.configTab === "soul") {
    const res = await api("GET", botPath("/soul"));
    document.getElementById("soul-editor").value = res.soul || "";
  } else if (state.configTab === "skills") {
    renderSkillFilters();
    const res = await api("GET", botPath("/skills"));
    state.skillsCache = res.skills || [];
    renderSkillsList();
  } else if (state.configTab === "mcp") {
    const res = await api("GET", botPath("/mcp"));
    state.mcpCache = res.servers || [];
    renderMCPCardList(document.getElementById("mcp-list"), state.mcpCache, false);
  }
}

async function openSkillEditor(name) {
  try {
    const doc = await api("GET", botPath("/skills/" + encodeURIComponent(name)));
    state.editingSkill = name;
    state.skillDoc = doc;
    document.getElementById("skill-editor-title").textContent = name + " (" + sourceLabel(doc.source) + (doc.overridesGlobal ? " / " + t("badge.override") : "") + ")";
    document.getElementById("skill-editor").value = doc.content || "";
    const warnBox = document.getElementById("skill-warnings");
    if (warnBox) {
      if (doc.warnings?.length) {
        warnBox.textContent = doc.warnings.map((w) => "[" + w.code + "] " + w.message).join("\n");
        warnBox.classList.remove("hidden");
      } else {
        warnBox.textContent = "";
        warnBox.classList.add("hidden");
      }
    }
    const diffBar = document.getElementById("skill-override-bar");
    const diffBox = document.getElementById("skill-global-diff");
    diffBox.classList.add("hidden");
    if (doc.overridesGlobal && doc.globalContent) {
      diffBar.classList.remove("hidden");
      diffBox.textContent = doc.globalContent;
      document.getElementById("toggle-global-diff-btn").textContent = t("btn.compareGlobal");
    } else {
      diffBar.classList.add("hidden");
      diffBox.textContent = "";
    }
    const delBtn = document.getElementById("delete-skill-btn");
    delBtn.classList.toggle("hidden", doc.source !== "bot");
    delBtn.textContent = doc.overridesGlobal ? t("btn.restoreGlobal") : t("btn.delete");

    const shareBox = document.getElementById("skill-manager-share");
    if (state.isManager && doc.source === "bot") {
      shareBox.classList.remove("hidden");
      const targetSel = document.getElementById("copy-skill-target");
      clear(targetSel);
      for (const b of (state.allBots || [])) {
        if (b.id === state.botId) continue;
        const opt = el("option", "", b.id);
        opt.value = b.id;
        targetSel.appendChild(opt);
      }
      document.getElementById("copy-skill-btn").classList.toggle("hidden", targetSel.options.length === 0);
      targetSel.classList.toggle("hidden", targetSel.options.length === 0);
    } else {
      shareBox.classList.add("hidden");
    }

    const filesSection = document.getElementById("skill-files-section");
    filesSection.classList.remove("hidden");
    const editableFiles = doc.source === "bot";
    document.getElementById("add-skill-file-btn").classList.toggle("hidden", !editableFiles);
    renderCompanionFilesList(document.getElementById("skill-files-list"), doc.files || [], "bot", name, editableFiles);

    sheets.skill.open();
  } catch (err) {
    toast(err.message, true);
  }
}

async function openHistorySheet(kind) {
  try {
    const res = await api("GET", botPath("/" + kind + "/history"));
    const box = document.getElementById("history-list");
    clear(box);
    const revs = res.revisions || [];
    if (revs.length === 0) {
      box.appendChild(el("div", "empty", t("empty.history")));
    } else {
      for (const rev of revs) {
        const row = el("div", "list-item list-item-col");
        const top = el("div", "row gap-sm");
        const main = el("div", "list-item-main");
        main.appendChild(el("div", "list-item-title mono", "#" + rev.id + " - " + (rev.actor || "system")));
        main.appendChild(el("div", "list-item-sub mono", fmtTime(rev.createdAt)));
        const btn = el("button", "btn btn-tinted btn-sm", t("btn.revert"));
        btn.type = "button";
        btn.addEventListener("click", async () => {
          if (!confirm(t("confirm.revert"))) return;
          try {
            const out = await api("POST", botPath("/" + kind + "/revert"), { id: rev.id });
            if (kind === "memory") document.getElementById("memory-editor").value = out.content || "";
            else document.getElementById("soul-editor").value = out.soul || "";
            hapticNotify("success");
            toast(t("toast.reverted"));
            sheets.history.close();
          } catch (err) {
            toast(err.message, true);
          }
        });
        top.appendChild(main);
        top.appendChild(btn);
        row.appendChild(top);
        row.appendChild(el("div", "muted small mono mt-sm", (rev.content || "").slice(0, 180)));
        box.appendChild(row);
      }
    }
    sheets.history.open();
  } catch (err) {
    toast(err.message, true);
  }
}

async function refreshFiles(dir) {
  try {
    const data = await api("GET", botPath("/files?path=" + encodeURIComponent(dir || "")));
    state.currentDir = data.path || "";
    document.getElementById("file-breadcrumb").textContent = "/" + state.currentDir;
    document.getElementById("file-up-btn").classList.toggle("hidden", !state.currentDir);
    const box = document.getElementById("file-list");
    clear(box);
    const entries = data.entries || [];
    if (entries.length === 0) {
      box.appendChild(el("div", "empty", t("empty.dir")));
      return;
    }
    for (const entry of entries) {
      const row = el("div", "list-item clickable");
      const main = el("div", "list-item-main");
      main.appendChild(el("div", "list-item-title mono", (entry.isDir ? "[DIR] " : "") + entry.name));
      row.appendChild(main);
      if (!entry.isDir) {
        row.appendChild(el("span", "muted small num", fmtBytes(entry.size || 0)));
      }
      row.appendChild(makeChevron());
      row.addEventListener("click", () => {
        hapticSelect();
        if (entry.isDir) {
          refreshFiles(entry.path);
        } else {
          previewFile(entry.path);
        }
      });
      box.appendChild(row);
    }
  } catch (err) {
    toast(err.message, true);
  }
}

async function previewFile(path) {
  try {
    const data = await api("GET", botPath("/files/preview?path=" + encodeURIComponent(path)));
    state.previewPath = path;
    document.getElementById("file-preview-name").textContent = path + (data.truncated ? t("file.truncated") : "");
    document.getElementById("file-preview-body").textContent = data.binary ? t("file.binary", { size: fmtBytes(data.size || 0) }) : (data.content || "");
    sheets.file.open();
  } catch (err) {
    toast(err.message, true);
  }
}

async function refreshSystem() {
  if (!state.isManager) return;
  try {
    const botsRes = await api("GET", "/api/manager/bots");
    state.allBots = botsRes.bots || [];
    const box = document.getElementById("sys-bots-list");
    clear(box);
    const switcher = document.getElementById("bot-switcher");
    clear(switcher);
    for (const b of state.allBots) {
      const opt = el("option", "", b.id);
      opt.value = b.id;
      if (b.id === state.botId) opt.selected = true;
      switcher.appendChild(opt);

      const row = el("div", "list-item list-item-col");
      const top = el("div", "row gap-sm");
      const main = el("div", "list-item-main");
      main.appendChild(el("div", "list-item-title", b.name + " (" + b.id + ")"));
      main.appendChild(el("div", "list-item-sub mono", b.provider + (b.model ? " - " + b.model : "") + (b.error ? " - " + b.error : "")));
      top.appendChild(main);
      const cls = b.state === "running" ? "badge-ok" : b.state === "failed" ? "badge-fail" : "badge-muted";
      top.appendChild(el("span", "badge " + cls, botStateLabel(b.state)));
      row.appendChild(top);
      const actions = el("div", "row gap-sm mt-sm");
      const restart = el("button", "btn btn-ghost btn-sm", t("btn.restart"));
      restart.type = "button";
      restart.addEventListener("click", async () => {
        hapticImpact("light");
        try {
          await api("POST", "/api/manager/bots/" + encodeURIComponent(b.id) + "/restart");
          hapticNotify("success");
          toast(t("toast.restartedName", { name: b.id }));
          refreshSystem();
        } catch (err) { toast(err.message, true); }
      });
      const stop = el("button", "btn btn-danger-outline btn-sm", t("btn.stop"));
      stop.type = "button";
      stop.addEventListener("click", async () => {
        hapticImpact("light");
        try {
          await api("POST", "/api/manager/bots/" + encodeURIComponent(b.id) + "/stop");
          toast(t("toast.stoppedName", { name: b.id }));
          refreshSystem();
        } catch (err) { toast(err.message, true); }
      });
      actions.appendChild(restart);
      actions.appendChild(stop);
      row.appendChild(actions);
      box.appendChild(row);
    }

    const gRes = await api("GET", "/api/manager/skills/global");
    const gBox = document.getElementById("global-skills-list");
    clear(gBox);
    const gSkills = gRes.skills || [];
    if (gSkills.length === 0) {
      gBox.appendChild(el("div", "empty", t("empty.globalSkills")));
    } else {
      for (const doc of gSkills) {
        const row = el("div", "list-item clickable");
        const main = el("div", "list-item-main");
        main.appendChild(el("div", "list-item-title mono", doc.name));
        main.appendChild(el("div", "list-item-sub", doc.description || ""));
        const right = el("div", "row gap-xs wrap");
        if (doc.disabledBy?.length) right.appendChild(el("span", "badge badge-warn", t("badge.disabledBy", { n: doc.disabledBy.length })));
        if (doc.overriddenBy?.length) right.appendChild(el("span", "badge badge-info", t("badge.overriddenBy", { n: doc.overriddenBy.length })));
        right.appendChild(makeChevron());
        row.appendChild(main);
        row.appendChild(right);
        row.addEventListener("click", async () => {
          const full = await api("GET", "/api/manager/skills/global/" + encodeURIComponent(doc.name));
          state.editingGlobalSkill = doc.name;
          state.globalSkillDoc = full;
          document.getElementById("global-skill-name").value = doc.name;
          document.getElementById("global-skill-editor").value = full.content || "";
          document.getElementById("delete-global-skill-btn").classList.remove("hidden");
          const filesSec = document.getElementById("global-skill-files-section");
          filesSec.classList.remove("hidden");
          renderCompanionFilesList(document.getElementById("global-skill-files-list"), full.files || [], "global", doc.name, true);
          sheets.globalSkill.open();
        });
        gBox.appendChild(row);
      }
    }

    const gmRes = await api("GET", "/api/manager/mcp/global");
    state.globalMcpCache = gmRes.servers || [];
    renderMCPCardList(document.getElementById("global-mcp-list"), state.globalMcpCache, true);
  } catch (err) {
    toast(err.message, true);
  }
}

async function runDoctor() {
  const btn = document.getElementById("sys-doctor-btn");
  btn.disabled = true;
  try {
    const res = await api("GET", "/api/manager/doctor");
    const box = document.getElementById("sys-doctor-list");
    clear(box);
    for (const c of (res.checks || [])) {
      const row = el("div", "list-item");
      const main = el("div", "list-item-main");
      main.appendChild(el("div", "list-item-title mono", c.area));
      main.appendChild(el("div", "list-item-sub", c.message));
      const cls = c.level === "OK" ? "badge-ok" : c.level === "WARN" ? "badge-warn" : "badge-fail";
      row.appendChild(main);
      row.appendChild(el("span", "badge " + cls, c.level));
      box.appendChild(row);
    }
  } catch (err) {
    toast(err.message, true);
  } finally {
    btn.disabled = false;
  }
}

function activeViewName() {
  return state.activeView || "overview";
}

function animateViewEnter(viewEl, dir) {
  if (!viewEl) return;
  if (viewSpring) viewSpring.stop();
  if (viewFadeSpring) viewFadeSpring.stop();
  if (prefersReducedMotion()) {
    viewEl.style.transform = "none";
    viewEl.style.opacity = "1";
    return;
  }
  const startX = dir * 16;
  viewSpring = createSpring(startX, { dampingRatio: 1.0, response: 0.3, precision: 0.25 }, (x) => {
    viewEl.style.transform = Math.abs(x) < 0.2 ? "none" : "translate3d(" + x.toFixed(2) + "px, 0, 0)";
  });
  viewFadeSpring = createSpring(0.25, { dampingRatio: 1.0, response: 0.26, precision: 0.01 }, (o) => {
    viewEl.style.opacity = Math.max(0, Math.min(1, o)).toFixed(3);
  });
  viewSpring.setTarget(0);
  viewFadeSpring.setTarget(1);
}

function switchView(name, skipAnim = false) {
  const prevIdx = VIEW_ORDER.indexOf(state.activeView);
  const nextIdx = VIEW_ORDER.indexOf(name);
  const dir = nextIdx >= prevIdx ? 1 : -1;
  state.activeView = name;

  document.querySelectorAll(".view").forEach((v) => v.classList.add("hidden"));
  const targetView = document.getElementById("view-" + name);
  targetView.classList.remove("hidden");
  document.querySelectorAll(".tab-btn").forEach((b) => b.classList.toggle("active", b.dataset.view === name));

  if (tabIndicatorCtrl) tabIndicatorCtrl.sync(skipAnim);
  segControllers.forEach((c) => c.sync(true));
  if (!skipAnim) animateViewEnter(targetView, dir);
  window.scrollTo({ top: 0, behavior: "auto" });

  if (name === "overview") { refreshOverview(); refreshQueue(); }
  else if (name === "schedules") refreshSchedules();
  else if (name === "usage") refreshUsage();
  else if (name === "config") refreshConfigPane().catch((e) => toast(e.message, true));
  else if (name === "files") refreshFiles(state.currentDir);
  else if (name === "system") refreshSystem();
}

function bindUI() {
  document.getElementById("lang-btn").addEventListener("click", () => {
    hapticSelect();
    state.lang = state.lang === "zh" ? "en" : "zh";
    saveLang(state.lang);
    applyI18n();
    const view = activeViewName();
    if (view === "overview") refreshQueue();
    else if (view === "schedules") refreshSchedules();
    else if (view === "usage") refreshUsage();
    else if (view === "config") refreshConfigPane().catch((e) => toast(e.message, true));
    else if (view === "files") refreshFiles(state.currentDir);
    else if (view === "system") refreshSystem();
  });

  document.querySelectorAll(".tab-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      if (btn.dataset.view === state.activeView) return;
      hapticSelect();
      switchView(btn.dataset.view);
    });
  });

  document.getElementById("refresh-btn").addEventListener("click", () => {
    hapticImpact("light");
    switchView(activeViewName(), true);
  });

  document.getElementById("bot-switcher").addEventListener("change", (ev) => {
    hapticSelect();
    state.botId = ev.target.value;
    state.currentDir = "";
    state.models = [];
    state.activity = [];
    renderActivity();
    if (activeSheet) activeSheet.close(0, true);
    connectSSE();
    switchView("overview");
  });

  document.getElementById("stop-btn").addEventListener("click", async () => {
    hapticImpact("medium");
    try {
      await api("POST", botPath("/stop"));
      toast(t("toast.stopRequested"));
      refreshOverview();
    } catch (err) { toast(err.message, true); }
  });

  document.getElementById("load-models-btn").addEventListener("click", loadModels);
  document.getElementById("model-search").addEventListener("input", renderModelList);
  document.getElementById("apply-model-btn").addEventListener("click", () => setModel(document.getElementById("model-search").value.trim()));
  document.getElementById("default-model-btn").addEventListener("click", () => {
    document.getElementById("model-search").value = "";
    setModel("");
  });
  document.getElementById("retry-outbox-btn").addEventListener("click", async () => {
    hapticImpact("light");
    await api("POST", botPath("/outbox/retry"));
    toast(t("toast.retryTriggered"));
    refreshQueue();
  });
  document.getElementById("clear-log-btn").addEventListener("click", () => {
    hapticSelect();
    state.activity = [];
    renderActivity();
  });
  document.getElementById("clear-history-btn").addEventListener("click", async () => {
    if (!confirm(t("confirm.clearHistory"))) return;
    try {
      const res = await api("POST", botPath("/clear"), { reset: false });
      hapticNotify("success");
      toast(res.message || t("toast.cleared"));
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("reset-memory-btn").addEventListener("click", async () => {
    if (!confirm(t("confirm.resetMemory"))) return;
    try {
      const res = await api("POST", botPath("/clear"), { reset: true });
      hapticNotify("success");
      toast(res.message || t("toast.reset"));
    } catch (err) { toast(err.message, true); }
  });

  // Schedule bottom sheet
  renderWeekdayPicker();
  document.getElementById("sch-type").addEventListener("change", syncSchFields);
  document.getElementById("sch-kind").addEventListener("change", syncSchFields);
  document.getElementById("toggle-sch-form-btn").addEventListener("click", () => {
    hapticImpact("light");
    if (state.overview?.timezone) document.getElementById("sch-tz").value = state.overview.timezone;
    syncSchFields();
    sheets.schedule.open();
  });
  document.getElementById("cancel-sch-form-btn").addEventListener("click", () => {
    sheets.schedule.close();
  });
  document.getElementById("sch-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const tp = document.getElementById("sch-type").value;
    let scheduleKind = "calendar";
    let scheduleSpec = "";
    if (tp === "daily") {
      scheduleSpec = "daily " + document.getElementById("sch-time").value.trim();
    } else if (tp === "weekly") {
      const days = WEEKDAYS.filter((d) => state.selectedWeekdays.has(d)).join(",");
      scheduleSpec = "weekly " + days + " " + document.getElementById("sch-time").value.trim();
    } else if (tp === "once") {
      scheduleKind = "once";
      scheduleSpec = document.getElementById("sch-at").value.trim();
    } else {
      scheduleKind = "interval";
      scheduleSpec = document.getElementById("sch-every").value.trim();
    }
    try {
      await api("POST", botPath("/schedules"), {
        kind: document.getElementById("sch-kind").value,
        name: document.getElementById("sch-name").value.trim(),
        payload: document.getElementById("sch-payload").value.trim(),
        scheduleKind,
        scheduleSpec,
        timezone: document.getElementById("sch-tz").value.trim(),
        misfirePolicy: document.getElementById("sch-misfire").value,
        model: document.getElementById("sch-model").value.trim(),
        precheckCmd: document.getElementById("sch-precheck").value.trim(),
        isolatedSession: document.getElementById("sch-isolated").checked,
        silentIfEmpty: document.getElementById("sch-silent").checked,
        rememberLastRun: document.getElementById("sch-remember").checked,
      });
      document.getElementById("sch-form").reset();
      syncSchFields();
      sheets.schedule.close();
      hapticNotify("success");
      toast(t("toast.schCreated"));
      refreshSchedules();
      refreshOverview();
    } catch (err) { toast(err.message, true); }
  });

  // Usage period segmented control
  document.querySelectorAll("#usage-periods .seg-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      if (state.usagePeriod === btn.dataset.period) return;
      hapticSelect();
      document.querySelectorAll("#usage-periods .seg-btn").forEach((b) => b.classList.remove("active"));
      btn.classList.add("active");
      state.usagePeriod = btn.dataset.period;
      segControllers[0]?.sync(false);
      refreshUsage();
    });
  });

  // Config subtabs segmented control
  document.querySelectorAll("#config-tabs .seg-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      if (state.configTab === btn.dataset.sub) return;
      hapticSelect();
      document.querySelectorAll("#config-tabs .seg-btn").forEach((b) => b.classList.remove("active"));
      btn.classList.add("active");
      state.configTab = btn.dataset.sub;
      document.querySelectorAll(".cfg-pane").forEach((p) => p.classList.add("hidden"));
      document.getElementById("cfg-" + state.configTab).classList.remove("hidden");
      segControllers[1]?.sync(false);
      refreshConfigPane().catch((e) => toast(e.message, true));
    });
  });

  document.getElementById("save-memory-btn").addEventListener("click", async () => {
    try {
      await api("PUT", botPath("/memory"), { content: document.getElementById("memory-editor").value });
      hapticNotify("success");
      toast(t("toast.memorySaved"));
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("save-soul-btn").addEventListener("click", async () => {
    try {
      await api("PUT", botPath("/soul"), { soul: document.getElementById("soul-editor").value });
      hapticNotify("success");
      toast(t("toast.soulSaved"));
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("skill-search").addEventListener("input", renderSkillsList);
  document.getElementById("new-skill-btn").addEventListener("click", () => {
    const name = document.getElementById("skill-name-input").value.trim();
    if (!name) { toast(t("toast.enterSkillName"), true); return; }
    hapticImpact("light");
    state.editingSkill = name;
    state.skillDoc = null;
    document.getElementById("skill-editor-title").textContent = t("skill.newPrivate", { name });
    document.getElementById("skill-editor").value = "---\nname: " + name + "\ndescription: " + t("skill.defaultDesc") + "\n---\n\n# " + name + "\n\n" + t("skill.defaultBody") + "\n";
    const warnBox = document.getElementById("skill-warnings");
    warnBox.textContent = "";
    warnBox.classList.add("hidden");
    document.getElementById("skill-override-bar").classList.add("hidden");
    document.getElementById("skill-global-diff").classList.add("hidden");
    document.getElementById("skill-manager-share").classList.add("hidden");
    document.getElementById("skill-files-section").classList.add("hidden");
    document.getElementById("delete-skill-btn").classList.add("hidden");
    sheets.skill.open();
  });
  document.getElementById("toggle-global-diff-btn").addEventListener("click", () => {
    const diffBox = document.getElementById("skill-global-diff");
    const hidden = diffBox.classList.toggle("hidden");
    document.getElementById("toggle-global-diff-btn").textContent = t(hidden ? "btn.compareGlobal" : "btn.hideGlobal");
  });
  document.getElementById("promote-skill-btn").addEventListener("click", async () => {
    if (!state.editingSkill) return;
    try {
      await api("POST", "/api/manager/skills/promote", { sourceBotId: state.botId, name: state.editingSkill, overwrite: true });
      hapticNotify("success");
      toast(t("toast.promoted"));
      refreshConfigPane();
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("copy-skill-btn").addEventListener("click", async () => {
    const target = document.getElementById("copy-skill-target").value;
    if (!state.editingSkill || !target) return;
    try {
      await api("POST", "/api/manager/skills/copy", { sourceBotId: state.botId, targetBotId: target, name: state.editingSkill, overwrite: true });
      hapticNotify("success");
      toast(t("toast.copied", { bot: target }));
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("add-skill-file-btn").addEventListener("click", () => {
    if (!state.editingSkill) return;
    openSkillFileSheet("bot", state.editingSkill, "", true);
  });
  document.getElementById("add-global-skill-file-btn").addEventListener("click", () => {
    if (!state.editingGlobalSkill) return;
    openSkillFileSheet("global", state.editingGlobalSkill, "", true);
  });
  document.getElementById("close-skill-file-btn").addEventListener("click", () => sheets.skillFile.close());
  document.getElementById("save-skill-file-btn").addEventListener("click", async () => {
    const ctx = state.skillFileCtx;
    if (!ctx) return;
    const relPath = document.getElementById("skill-file-path").value.trim();
    if (!relPath) { toast(t("toast.nameRequired"), true); return; }
    const base = ctx.scope === "global"
      ? "/api/manager/skills/global/" + encodeURIComponent(ctx.skillName)
      : botPath("/skills/" + encodeURIComponent(ctx.skillName));
    try {
      await api("PUT", base + "/file", { path: relPath, content: document.getElementById("skill-file-editor").value });
      hapticNotify("success");
      toast(t("toast.fileSaved"));
      sheets.skillFile.close();
      if (ctx.scope === "global") {
        const full = await api("GET", base);
        renderCompanionFilesList(document.getElementById("global-skill-files-list"), full.files || [], "global", ctx.skillName, true);
      } else {
        openSkillEditor(ctx.skillName);
      }
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("delete-skill-file-btn").addEventListener("click", async () => {
    const ctx = state.skillFileCtx;
    if (!ctx || !ctx.existingPath) return;
    if (!confirm(t("confirm.deleteFile", { path: ctx.existingPath }))) return;
    const base = ctx.scope === "global"
      ? "/api/manager/skills/global/" + encodeURIComponent(ctx.skillName)
      : botPath("/skills/" + encodeURIComponent(ctx.skillName));
    try {
      await api("DELETE", base + "/file?path=" + encodeURIComponent(ctx.existingPath));
      toast(t("toast.fileDeleted"));
      sheets.skillFile.close();
      if (ctx.scope === "global") {
        const full = await api("GET", base);
        renderCompanionFilesList(document.getElementById("global-skill-files-list"), full.files || [], "global", ctx.skillName, true);
      } else {
        openSkillEditor(ctx.skillName);
      }
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("save-skill-btn").addEventListener("click", async () => {
    if (!state.editingSkill) return;
    try {
      await api("PUT", botPath("/skills/" + encodeURIComponent(state.editingSkill)), { content: document.getElementById("skill-editor").value });
      hapticNotify("success");
      toast(t("toast.skillSaved"));
      sheets.skill.close();
      refreshConfigPane();
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("delete-skill-btn").addEventListener("click", async () => {
    if (!state.editingSkill) return;
    const msg = state.skillDoc?.overridesGlobal
      ? t("confirm.restoreGlobalSkill", { name: state.editingSkill })
      : t("confirm.deleteSkill", { name: state.editingSkill });
    if (!confirm(msg)) return;
    try {
      await api("DELETE", botPath("/skills/" + encodeURIComponent(state.editingSkill)));
      toast(t("toast.skillDeleted"));
      sheets.skill.close();
      refreshConfigPane();
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("close-skill-btn").addEventListener("click", () => {
    sheets.skill.close();
  });

  document.getElementById("open-mcp-add-btn").addEventListener("click", () => {
    hapticImpact("light");
    openMCPSheet("bot", null);
  });
  document.getElementById("open-mcp-import-btn").addEventListener("click", () => {
    hapticImpact("light");
    openMCPImportSheet("bot");
  });
  document.getElementById("new-global-mcp-btn").addEventListener("click", () => {
    hapticImpact("light");
    openMCPSheet("global", null);
  });
  document.getElementById("import-global-mcp-btn").addEventListener("click", () => {
    hapticImpact("light");
    openMCPImportSheet("global");
  });
  document.getElementById("close-mcp-btn").addEventListener("click", () => sheets.mcp.close());
  document.getElementById("close-mcp-import-btn").addEventListener("click", () => sheets.mcpImport.close());
  document.getElementById("mcp-transport").addEventListener("change", syncMCPFields);

  document.getElementById("mcp-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const name = document.getElementById("mcp-name").value.trim();
    const transport = document.getElementById("mcp-transport").value;
    const payload = { name, transport };
    if (transport === "http" || transport === "sse") {
      payload.url = document.getElementById("mcp-url").value.trim();
      payload.headers = parseKVLines(document.getElementById("mcp-headers").value);
    } else {
      payload.command = document.getElementById("mcp-cmd").value.trim();
      payload.args = parseShellArgs(document.getElementById("mcp-args").value.trim());
      payload.env = parseKVLines(document.getElementById("mcp-env").value);
    }
    try {
      const isGlobal = state.mcpScope === "global";
      if (state.editingMcpName) {
        const url = isGlobal
          ? "/api/manager/mcp/global/" + encodeURIComponent(state.editingMcpName)
          : botPath("/mcp/" + encodeURIComponent(state.editingMcpName));
        await api("PUT", url, payload);
        toast(t("toast.mcpUpdated"));
      } else {
        const url = isGlobal ? "/api/manager/mcp/global" : botPath("/mcp");
        await api("POST", url, payload);
        toast(t("toast.mcpAdded"));
      }
      hapticNotify("success");
      sheets.mcp.close();
      if (isGlobal) refreshSystem();
      else refreshConfigPane();
    } catch (err) { toast(err.message, true); }
  });

  document.getElementById("mcp-import-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const raw = document.getElementById("mcp-import-raw").value.trim();
    const overwrite = document.getElementById("mcp-import-overwrite").checked;
    const isGlobal = state.mcpScope === "global";
    const url = isGlobal ? "/api/manager/mcp/global/import" : botPath("/mcp/import");
    try {
      const res = await api("POST", url, { raw, overwrite });
      hapticNotify("success");
      toast(t("toast.mcpImported", { n: res.imported?.length || 0, s: res.skipped?.length || 0 }));
      sheets.mcpImport.close();
      if (isGlobal) refreshSystem();
      else refreshConfigPane();
    } catch (err) { toast(err.message, true); }
  });

  // Files
  document.getElementById("file-up-btn").addEventListener("click", () => {
    hapticSelect();
    const parts = state.currentDir.split("/").filter(Boolean);
    parts.pop();
    refreshFiles(parts.join("/"));
  });
  document.getElementById("file-close-btn").addEventListener("click", () => {
    sheets.file.close();
  });
  document.getElementById("file-send-btn").addEventListener("click", async () => {
    if (!state.previewPath) return;
    try {
      await api("POST", botPath("/files/send"), { path: state.previewPath });
      hapticNotify("success");
      toast(t("toast.sentToChat"));
    } catch (err) { toast(err.message, true); }
  });

  // System (manager)
  document.getElementById("sys-reload-btn").addEventListener("click", async () => {
    hapticImpact("light");
    try {
      await api("POST", "/api/manager/reload");
      hapticNotify("success");
      toast(t("toast.reloaded"));
      refreshSystem();
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("sys-doctor-btn").addEventListener("click", () => {
    hapticImpact("light");
    runDoctor();
  });
  document.getElementById("new-global-skill-btn").addEventListener("click", () => {
    hapticImpact("light");
    state.editingGlobalSkill = "";
    state.globalSkillDoc = null;
    document.getElementById("global-skill-name").value = "";
    document.getElementById("global-skill-editor").value = "---\nname: my-skill\ndescription: " + t("skill.globalDesc") + "\n---\n\n# My Skill\n\n" + t("skill.defaultBody") + "\n";
    document.getElementById("delete-global-skill-btn").classList.add("hidden");
    document.getElementById("global-skill-files-section").classList.add("hidden");
    sheets.globalSkill.open();
  });
  document.getElementById("save-global-skill-btn").addEventListener("click", async () => {
    const name = document.getElementById("global-skill-name").value.trim();
    if (!name) { toast(t("toast.nameRequired"), true); return; }
    try {
      await api("PUT", "/api/manager/skills/global/" + encodeURIComponent(name), { content: document.getElementById("global-skill-editor").value });
      hapticNotify("success");
      toast(t("toast.globalSkillSaved"));
      sheets.globalSkill.close();
      refreshSystem();
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("delete-global-skill-btn").addEventListener("click", async () => {
    const name = state.editingGlobalSkill || document.getElementById("global-skill-name").value.trim();
    if (!name || !confirm(t("confirm.deleteGlobalSkill", { name }))) return;
    try {
      await api("DELETE", "/api/manager/skills/global/" + encodeURIComponent(name));
      toast(t("toast.globalSkillDeleted"));
      sheets.globalSkill.close();
      refreshSystem();
    } catch (err) { toast(err.message, true); }
  });
  document.getElementById("close-global-skill-btn").addEventListener("click", () => {
    sheets.globalSkill.close();
  });

  // Search history sheet
  document.getElementById("open-search-btn").addEventListener("click", () => {
    hapticImpact("light");
    sheets.search.open();
  });
  document.getElementById("close-search-btn").addEventListener("click", () => sheets.search.close());
  document.getElementById("search-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const q = document.getElementById("search-input").value.trim();
    const box = document.getElementById("search-results");
    clear(box);
    if (!q) return;
    try {
      const res = await api("GET", botPath("/search?q=" + encodeURIComponent(q)));
      const hits = res.results || [];
      if (hits.length === 0) {
        box.appendChild(el("div", "empty", t("empty.search")));
        return;
      }
      for (const h of hits) {
        const row = el("div", "list-item list-item-col");
        row.appendChild(el("div", "list-item-sub mono", h.role + " - " + fmtTime(h.createdAt)));
        row.appendChild(el("div", "list-item-title small", h.snippet || h.content));
        box.appendChild(row);
      }
    } catch (err) {
      toast(err.message, true);
    }
  });

  // Revision history & prompt preview & toggles
  document.getElementById("memory-history-btn").addEventListener("click", () => openHistorySheet("memory"));
  document.getElementById("soul-history-btn").addEventListener("click", () => openHistorySheet("soul"));
  document.getElementById("close-history-btn").addEventListener("click", () => sheets.history.close());
  document.getElementById("close-prompt-btn").addEventListener("click", () => sheets.prompt.close());
  document.getElementById("preview-prompt-btn").addEventListener("click", async () => {
    hapticImpact("light");
    try {
      const res = await api("GET", botPath("/prompt-preview"));
      const meta = document.getElementById("prompt-meta");
      clear(meta);
      meta.appendChild(el("span", "badge badge-ok mono", fmtBytes(res.totalBytes || 0)));
      for (const s of (res.sections || [])) {
        meta.appendChild(el("span", "badge badge-muted mono", s.name + ": " + fmtBytes(s.bytes || 0)));
      }
      document.getElementById("prompt-preview-body").textContent = res.content || "";
      sheets.prompt.open();
    } catch (err) {
      toast(err.message, true);
    }
  });
  document.getElementById("toggle-auto-memory-btn").addEventListener("click", async () => {
    hapticSelect();
    try {
      const next = !Boolean(state.overview?.autoMemory);
      const res = await api("PUT", botPath("/settings/auto-memory"), { enabled: next });
      state.overview = res.overview;
      renderOverview();
      toast(t("toast.saved"));
    } catch (err) {
      toast(err.message, true);
    }
  });
  document.getElementById("toggle-voice-reply-btn").addEventListener("click", async () => {
    if (!state.overview?.ttsAvailable) return;
    hapticSelect();
    try {
      const next = !Boolean(state.overview?.voiceReply);
      const res = await api("PUT", botPath("/settings/voice"), { enabled: next });
      state.overview = res.overview;
      renderOverview();
      toast(t("toast.saved"));
    } catch (err) {
      toast(err.message, true);
    }
  });
  document.getElementById("toggle-turn-summary-btn").addEventListener("click", async () => {
    hapticSelect();
    try {
      const next = !Boolean(state.overview?.turnSummary);
      const res = await api("PUT", botPath("/settings/turn-summary"), { enabled: next });
      state.overview = res.overview;
      renderOverview();
      toast(t("toast.saved"));
    } catch (err) {
      toast(err.message, true);
    }
  });
  document.getElementById("chat-lang-select").addEventListener("change", async (ev) => {
    hapticSelect();
    try {
      const res = await api("PUT", botPath("/settings/chat-lang"), { lang: ev.target.value });
      state.overview = res.overview;
      renderOverview();
      toast(t("toast.saved"));
    } catch (err) {
      toast(err.message, true);
    }
  });

  // Webhooks sheet
  document.getElementById("open-webhook-btn").addEventListener("click", () => {
    hapticImpact("light");
    document.getElementById("webhook-created-box").classList.add("hidden");
    sheets.webhook.open();
  });
  document.getElementById("close-webhook-btn").addEventListener("click", () => sheets.webhook.close());
  document.getElementById("webhook-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    try {
      const res = await api("POST", botPath("/webhooks"), {
        name: document.getElementById("wh-name").value.trim(),
        model: document.getElementById("wh-model").value.trim(),
        promptTemplate: document.getElementById("wh-template").value.trim(),
      });
      const box = document.getElementById("webhook-created-box");
      box.textContent = "URL: " + location.origin + res.path + "\nSecret: " + (res.webhook?.secret || "");
      box.classList.remove("hidden");
      document.getElementById("webhook-form").reset();
      hapticNotify("success");
      toast(t("toast.webhookCreated"));
      refreshWebhooks();
    } catch (err) {
      toast(err.message, true);
    }
  });
}

async function init() {
  if (tg) {
    tg.ready();
    tg.expand();
    syncTelegramTheme();
    try { tg.onEvent("themeChanged", syncTelegramTheme); } catch (_) {}
  }
  state.lang = detectLang();
  applyI18n();
  const params = new URLSearchParams(window.location.search);
  const botId = params.get("bot") || "";
  const initData = tg?.initData || "";
  if (!botId || !initData) {
    showGate(t("gate.openFromTg"));
    return;
  }
  try {
    const resp = await fetch("/api/auth", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ botId, initData }),
    });
    const data = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      showGate(data.error || t("gate.authFailed"));
      return;
    }
    if (!getSavedLang()) {
      const nextLang = detectLang(data.user?.language_code);
      if (nextLang !== state.lang) {
        state.lang = nextLang;
        applyI18n();
      }
    }
    state.token = data.token;
    state.botId = data.botId;
    state.homeBotId = data.botId;
    state.isManager = Boolean(data.isManager);
    document.getElementById("gate").classList.add("hidden");
    document.getElementById("app").classList.remove("hidden");
    if (state.isManager) {
      document.getElementById("tab-system").classList.remove("hidden");
      document.getElementById("bot-switcher").classList.remove("hidden");
      refreshSystem();
    }
    initMotionControllers();
    bindUI();
    renderActivity();
    requestAnimationFrame(() => {
      if (tabIndicatorCtrl) tabIndicatorCtrl.sync(true);
      segControllers.forEach((c) => c.sync(true));
    });
    await refreshOverview();
    await refreshQueue();
    connectSSE();
  } catch (err) {
    showGate(t("gate.connFailed", { msg: err.message }));
  }
}

init();
