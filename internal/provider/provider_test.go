package provider

import (
	"strings"
	"testing"
)

func TestCommandEnvAddsTurnScopedTools(t *testing.T) {
	t.Setenv("PATH", "/provider/bin:/usr/bin")
	t.Setenv("TGBOT_SEND_SOCKET", "stale-socket")
	t.Setenv("TGBOT_SKILL_SOCKET", "stale-skill-socket")
	t.Setenv("TGBOT_MANAGER_SOCKET", "stale-manager-socket")
	input := TurnInput{ToolPath: "/private/bot/tools", SendSocket: "/tmp/task/send.sock", SkillSocket: "/tmp/task/skill.sock", ManagerSocket: "/tmp/task/manager.sock", AgentDir: "/private/bot/pi-agent"}
	values := input.CommandEnv()
	var pathValues, socketValues, skillSocketValues, managerSocketValues, agentDirValues []string
	for _, value := range values {
		if strings.HasPrefix(value, "PATH=") {
			pathValues = append(pathValues, strings.TrimPrefix(value, "PATH="))
		}
		if strings.HasPrefix(value, "TGBOT_SEND_SOCKET=") {
			socketValues = append(socketValues, strings.TrimPrefix(value, "TGBOT_SEND_SOCKET="))
		}
		if strings.HasPrefix(value, "TGBOT_SKILL_SOCKET=") {
			skillSocketValues = append(skillSocketValues, strings.TrimPrefix(value, "TGBOT_SKILL_SOCKET="))
		}
		if strings.HasPrefix(value, "TGBOT_MANAGER_SOCKET=") {
			managerSocketValues = append(managerSocketValues, strings.TrimPrefix(value, "TGBOT_MANAGER_SOCKET="))
		}
		if strings.HasPrefix(value, "PI_CODING_AGENT_DIR=") {
			agentDirValues = append(agentDirValues, strings.TrimPrefix(value, "PI_CODING_AGENT_DIR="))
		}
	}
	if len(pathValues) != 1 || pathValues[0] != "/private/bot/tools:/provider/bin:/usr/bin" {
		t.Fatalf("PATH values = %#v", pathValues)
	}
	if len(socketValues) != 1 || socketValues[0] != "/tmp/task/send.sock" {
		t.Fatalf("send socket values = %#v", socketValues)
	}
	if len(skillSocketValues) != 1 || skillSocketValues[0] != "/tmp/task/skill.sock" {
		t.Fatalf("skill socket values = %#v", skillSocketValues)
	}
	if len(managerSocketValues) != 1 || managerSocketValues[0] != "/tmp/task/manager.sock" {
		t.Fatalf("manager socket values = %#v", managerSocketValues)
	}
	if len(agentDirValues) != 1 || agentDirValues[0] != "/private/bot/pi-agent" {
		t.Fatalf("Pi agent dir values = %#v", agentDirValues)
	}
}
