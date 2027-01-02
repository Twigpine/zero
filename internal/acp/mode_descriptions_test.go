package acp

import (
	"maps"
	"testing"

	"github.com/Twigpine/zero/internal/agent"
)

func TestModeDescriptionsMatchActualPermissionBehavior(t *testing.T) {
	modes := (&Agent{}).modeState(&acpSession{mode: agent.PermissionModeAsk})
	if len(modes.AvailableModes) != 3 {
		t.Fatalf("AvailableModes = %d, want 3", len(modes.AvailableModes))
	}

	byID := make(map[string]string)
	for _, m := range modes.AvailableModes {
		byID[m.ID] = m.Description
	}

	want := map[string]string{
		string(agent.PermissionModeAuto): "Changes files only through exec_command in the workspace; asks before destructive commands, commands without a sandbox, writes outside the workspace, or network access not already allowed in settings.",
		string(agent.PermissionModeAsk):  "Edits files and runs commands in the workspace; asks before destructive commands, commands without a sandbox, writes outside the workspace, or network access not already allowed in settings.",
		string(agent.PermissionModePlan): "Read-only planning; write and shell tools are hidden.",
	}
	if !maps.Equal(byID, want) {
		t.Fatalf("mode descriptions = %v, want %v", byID, want)
	}

	options := (&Agent{}).configOptions(&acpSession{mode: agent.PermissionModeAsk})
	var configByValue map[string]string
	for _, opt := range options {
		if opt.ID == configIDMode {
			configByValue = make(map[string]string)
			for _, v := range opt.Options {
				configByValue[v.Value] = v.Description
			}
		}
	}
	if !maps.Equal(byID, configByValue) {
		t.Fatalf("configOptions descriptions = %v, want %v", configByValue, byID)
	}
}
