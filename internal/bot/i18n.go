package bot

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

const (
	chatLangModeStateKey     = "chat_lang_mode"
	chatLangDetectedStateKey = "chat_lang_detected"
)

func normalizeLangCode(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	if code == "" {
		return ""
	}
	if strings.HasPrefix(code, "zh") {
		return "zh"
	}
	return "en"
}

func (r *Runtime) observeUserLang(ctx context.Context, langCode string) {
	detected := normalizeLangCode(langCode)
	if detected == "" {
		return
	}
	r.langMu.Lock()
	changed := r.detectedLang != detected
	r.detectedLang = detected
	r.langMu.Unlock()
	if changed && r.store != nil {
		_ = r.store.SetState(ctx, chatLangDetectedStateKey, detected)
	}
}

func (r *Runtime) ChatLangMode(ctx context.Context) string {
	if r.store == nil {
		return "auto"
	}
	var mode string
	if found, err := r.store.GetState(ctx, chatLangModeStateKey, &mode); err == nil && found {
		switch mode {
		case "zh", "en", "auto":
			return mode
		}
	}
	return "auto"
}

func (r *Runtime) SetChatLang(ctx context.Context, mode string) error {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode != "auto" && mode != "zh" && mode != "en" {
		return errors.New("lang must be auto, zh, or en")
	}
	if r.store == nil {
		return errors.New("store unavailable")
	}
	return r.store.SetState(ctx, chatLangModeStateKey, mode)
}

func (r *Runtime) chatLang(ctx context.Context) string {
	mode := r.ChatLangMode(ctx)
	if mode == "zh" || mode == "en" {
		return mode
	}
	r.langMu.Lock()
	cached := r.detectedLang
	r.langMu.Unlock()
	if cached == "zh" || cached == "en" {
		return cached
	}
	if r.store != nil {
		var saved string
		if found, err := r.store.GetState(ctx, chatLangDetectedStateKey, &saved); err == nil && found {
			if saved == "zh" || saved == "en" {
				r.langMu.Lock()
				r.detectedLang = saved
				r.langMu.Unlock()
				return saved
			}
		}
	}
	return "en"
}

var chatMessages = map[string]map[string]string{
	"en": {
		"btn.stop":            "Stop",
		"btn.cancel":          "Cancel",
		"btn.retry":           "Retry",
		"btn.switch_model":    "Switch Model",
		"btn.switch_provider": "Switch Provider",
		"btn.confirm_clear":   "Confirm Clear",
		"btn.confirm_reset":   "Confirm Reset",
		"btn.dashboard":       "Dashboard",
		"btn.status":          "Status",
		"btn.queue":           "Queue",
		"btn.usage":           "Usage",
		"btn.close":           "Close",
		"btn.prev":            "← Prev",
		"btn.next":            "Next →",
		"btn.back":            "← Back",
		"btn.enable_skill":    "Enable %s",
		"voice.transcript":    "Transcribed voice message: %s",
		"steer.accepted":      "Added to the active task.",
		"steer.indeterminate": "The active task may have received this message, but delivery could not be confirmed. It will not be replayed automatically.",
		"queue.receipt":       "Queued (#%d in line).",
		"queue.cancelled":     "Cancelled queued job #%d.",
		"task.stopped":        "Task stopped by owner.",
		"task.timed_out":      "Error: task timed out after %s",
		"task.stop_none":      "No task is currently running.",
		"task.stop_req":       "Stop requested for the active task.",
		"retry.submitted":     "Retrying...",
		"retry.queued":        "Retry queued (#%d).",
		"retry.failed":        "Could not retry job.",
		"clear.confirm":       "Clear conversation transcript, summary, and provider sessions? Project files and MEMORY.md will be kept.",
		"reset.confirm":       "Reset conversation transcript, summary, provider sessions, and MEMORY.md to default? Project files will be kept.",
		"confirm.cancelled":   "Action cancelled.",
		"menu.ready":          "Ready. Provider: %s\nModel: %s\nSend a task, or use the buttons below to manage this Bot.",
		"menu.controls":       "Provider, model, queue, and usage controls.",
		"menu.closed":         "Menu closed. Use /menu to show it again.",
		"progress.failed":     "failed",
		"progress.working":    "Working",
		"progress.cmd":        "Running command",
		"progress.read":       "Reading files",
		"progress.write":      "Updating files",
		"progress.send":       "Sending file",
		"progress.retry":      "Retrying turn",
		"progress.compact":    "Compacting context",
		"progress.error":      "Provider error",
		"skills.empty":        "No skills installed yet.",
		"skills.header":       "Skills (page %d/%d) — tap to toggle. Changes take effect on the next turn.",
		"skills.not_found":    "Skill %q not found. Use /skills to list available skills.",
		"skills.disabled":     "Skill %q is currently disabled. Enable it first to run it.",
		"skills.hint":         "Skill %q [%s]: %s\nUsage: /skill %s <prompt>",
		"skills.enabled_msg":  "Enabled skill %q.",
		"skills.disabled_msg": "Disabled skill %q.",
		"summary.status":      "Turn summary footer: %t\nUsage: /summary on|off",
		"summary.on":          "Turn summary footer enabled.",
		"summary.off":         "Turn summary footer disabled.",
		"lang.status":         "Chat language mode: %s (effective: %s)\nUsage: /lang auto|zh|en",
		"lang.updated":        "Chat language updated: %s",
	},
	"zh": {
		"btn.stop":            "停止",
		"btn.cancel":          "取消",
		"btn.retry":           "重试",
		"btn.switch_model":    "切换模型",
		"btn.switch_provider": "切换 Provider",
		"btn.confirm_clear":   "确认清空",
		"btn.confirm_reset":   "确认重置",
		"btn.dashboard":       "控制台",
		"btn.status":          "状态",
		"btn.queue":           "队列",
		"btn.usage":           "用量",
		"btn.close":           "关闭",
		"btn.prev":            "← 上一页",
		"btn.next":            "下一页 →",
		"btn.back":            "← 返回",
		"btn.enable_skill":    "启用 %s",
		"voice.transcript":    "语音转写：%s",
		"steer.accepted":      "已追加到当前任务。",
		"steer.indeterminate": "当前任务可能已收到此消息，但无法确认投递结果；不会自动重放。",
		"queue.receipt":       "已排队（当前第 %d 位）。",
		"queue.cancelled":     "已取消排队任务 #%d。",
		"task.stopped":        "任务已停止。",
		"task.timed_out":      "错误：任务在 %s 后超时",
		"task.stop_none":      "当前没有运行中的任务。",
		"task.stop_req":       "已请求停止当前任务。",
		"retry.submitted":     "已重新提交",
		"retry.queued":        "已重新排队（#%d）。",
		"retry.failed":        "无法重试该任务。",
		"clear.confirm":       "确定清空对话历史、摘要和 Provider 会话吗？项目文件和 MEMORY.md 会保留。",
		"reset.confirm":       "确定重置对话历史、摘要、Provider 会话和 MEMORY.md 吗？项目文件会保留。",
		"confirm.cancelled":   "已取消操作。",
		"menu.ready":          "已就绪。Provider：%s\n模型：%s\n发送任务即可开始，或使用下方按钮管理此 Bot。",
		"menu.controls":       "Provider、模型、队列与用量控制。",
		"menu.closed":         "菜单已关闭，使用 /menu 重新打开。",
		"progress.failed":     "失败",
		"progress.working":    "处理中",
		"progress.cmd":        "执行命令",
		"progress.read":       "读取文件",
		"progress.write":      "修改文件",
		"progress.send":       "发送文件",
		"progress.retry":      "重试中",
		"progress.compact":    "压缩上下文",
		"progress.error":      "Provider 错误",
		"skills.empty":        "暂无已安装的 Skill。",
		"skills.header":       "Skills（第 %d/%d 页）— 点击切换启用状态，下一轮对话生效。",
		"skills.not_found":    "未找到 Skill %q，使用 /skills 查看可用列表。",
		"skills.disabled":     "Skill %q 当前已禁用，请先启用后再使用。",
		"skills.hint":         "Skill %q [%s]：%s\n用法：/skill %s <任务>",
		"skills.enabled_msg":  "已启用 Skill %q。",
		"skills.disabled_msg": "已禁用 Skill %q。",
		"summary.status":      "单轮摘要尾注：%t\n用法：/summary on|off",
		"summary.on":          "已开启单轮摘要尾注。",
		"summary.off":         "已关闭单轮摘要尾注。",
		"lang.status":         "聊天语言模式：%s（当前生效：%s）\n用法：/lang auto|zh|en",
		"lang.updated":        "聊天语言已更新：%s",
	},
}

func chatText(lang, key string, args ...any) string {
	table := chatMessages["en"]
	if lang == "zh" {
		table = chatMessages["zh"]
	}
	tmpl, ok := table[key]
	if !ok {
		tmpl = chatMessages["en"][key]
	}
	if len(args) > 0 {
		return fmt.Sprintf(tmpl, args...)
	}
	return tmpl
}

func progressTextLang(lang string, elapsedSeconds int64, steps int64) string {
	if lang == "zh" {
		return fmt.Sprintf("处理中 %ds · %d 步", elapsedSeconds, steps)
	}
	unit := "steps"
	if steps == 1 {
		unit = "step"
	}
	return fmt.Sprintf("Working %ds · %d %s", elapsedSeconds, steps, unit)
}

func progressActionLang(lang, tool string) string {
	if lang != "zh" {
		return progressAction(tool)
	}
	tool = strings.ToLower(strings.TrimSpace(tool))
	switch {
	case strings.Contains(tool, "bash"), strings.Contains(tool, "shell"), strings.Contains(tool, "exec"), strings.Contains(tool, "command"):
		return chatText("zh", "progress.cmd")
	case strings.Contains(tool, "read"), strings.Contains(tool, "grep"), strings.Contains(tool, "find"), strings.Contains(tool, "ls"), strings.Contains(tool, "search"):
		return chatText("zh", "progress.read")
	case strings.Contains(tool, "write"), strings.Contains(tool, "edit"), strings.Contains(tool, "patch"), strings.Contains(tool, "file"):
		return chatText("zh", "progress.write")
	case strings.Contains(tool, "send"):
		return chatText("zh", "progress.send")
	case tool != "":
		return "运行 " + progressOneLine(tool)
	default:
		return chatText("zh", "progress.working")
	}
}

func progressStatusLang(lang, value string) string {
	if lang != "zh" {
		return progressStatus(value)
	}
	value = strings.ToLower(value)
	switch {
	case strings.Contains(value, "retry"):
		return chatText("zh", "progress.retry")
	case strings.Contains(value, "compact"):
		return chatText("zh", "progress.compact")
	default:
		return ""
	}
}
