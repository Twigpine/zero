package agent

import (
	"strconv"
	"strings"
	"testing"
)

func longSkillList(count int) []SkillInfo {
	// Realistic trigger-rich descriptions, under the 200-rune truncation.
	longDesc := strings.Repeat("use when the request touches deployments, release notes, or verification; ", 2) + "number "
	skills := make([]SkillInfo, 0, count)
	for i := range count {
		n := strconv.Itoa(i)
		skills = append(skills, SkillInfo{Name: "skill-" + n, Description: longDesc + n})
	}
	return skills
}

// 60 long descriptions are well past the budget. The first ones are listed with
// their description, and the others still by name.
func TestSkillsContextListsEveryNameWhenDescriptionsDoNotFit(t *testing.T) {
	got := skillsContext(Options{Skills: longSkillList(60)})
	if len(got) > skillsContextListBudget+1000 {
		t.Fatalf("skills block should stay bounded near the %d-byte budget, got %d bytes:\n%s", skillsContextListBudget, len(got), got)
	}
	if !strings.Contains(got, "- skill-0: use when") || !strings.Contains(got, "- skill-15: use when") {
		t.Fatalf("expected the first skills with their descriptions, got:\n%s", got)
	}
	for i := 40; i < 60; i++ {
		if !strings.Contains(got, "- skill-"+strconv.Itoa(i)+"\n") {
			t.Fatalf("skill-%d is not listed by name:\n%s", i, got)
		}
	}
	if strings.Contains(got, "more (call skill") {
		t.Fatalf("no skill should be left out:\n%s", got)
	}
}

func TestSkillsContextCapsLongList(t *testing.T) {
	// The names of 1000 skills alone are past the budget, so the overflow summary
	// must kick in while the block stays bounded.
	got := skillsContext(Options{Skills: longSkillList(1000)})
	if len(got) > skillsContextListBudget+1000 {
		t.Fatalf("skills block should stay bounded near the %d-byte budget, got %d bytes:\n%s", skillsContextListBudget, len(got), got)
	}
	if !strings.Contains(got, "more (call skill") {
		t.Fatalf("expected an overflow summary line, got:\n%s", got)
	}
	if !strings.Contains(got, "- skill-0\n") {
		t.Fatalf("expected the first skill to always be listed, got:\n%s", got)
	}
}

// A realistic mid-size skill set (20 skills, trigger-rich descriptions) must be
// listed in FULL — no overflow summary. This pins the fix for the old 640-byte
// budget, under which skills past ~#6 were invisible to the model and therefore
// never triggered.
func TestSkillsContextListsRealisticSetInFull(t *testing.T) {
	desc := "Use when the user asks about deployments, release notes, or pre-merge verification runs."
	skills := make([]SkillInfo, 0, 20)
	for i := 0; i < 20; i++ {
		skills = append(skills, SkillInfo{Name: "skill-" + strconv.Itoa(i), Description: desc})
	}
	got := skillsContext(Options{Skills: skills})
	if strings.Contains(got, "more (call skill") {
		t.Fatalf("20 described skills must all be listed without overflow, got:\n%s", got)
	}
	for i := 0; i < 20; i++ {
		if !strings.Contains(got, "- skill-"+strconv.Itoa(i)+":") {
			t.Fatalf("skill-%d missing from the list:\n%s", i, got)
		}
	}
}

func TestSkillsContext(t *testing.T) {
	if got := skillsContext(Options{}); got != "" {
		t.Fatalf("no skills should yield an empty section, got %q", got)
	}
	got := skillsContext(Options{Skills: []SkillInfo{
		{Name: "commit-writer", Description: "Write a conventional-commit message."},
		{Name: "  ", Description: "nameless, should be skipped"},
		{Name: "reviewer"},
	}})
	if !strings.Contains(got, "<available_skills>") || !strings.Contains(got, "</available_skills>") {
		t.Fatalf("missing available_skills block: %q", got)
	}
	if !strings.Contains(got, "- commit-writer: Write a conventional-commit message.") {
		t.Fatalf("missing commit-writer line: %q", got)
	}
	if !strings.Contains(got, "- reviewer\n") {
		t.Fatalf("reviewer (no description) line missing: %q", got)
	}
	if strings.Contains(got, "nameless") {
		t.Fatalf("nameless entry should be skipped: %q", got)
	}
}

func TestSystemPromptIncludesSkillsOnlyWhenInstalled(t *testing.T) {
	with := buildSystemPrompt(Options{Skills: []SkillInfo{
		{Name: "commit-writer", Description: "Write a commit message."},
	}})
	if !strings.Contains(with, "<available_skills>") || !strings.Contains(with, "skill tool") {
		t.Fatalf("expected available_skills guidance in system prompt: %q", with)
	}
	// Default (no skills) must reproduce the prior prompt: no skills block.
	without := buildSystemPrompt(Options{})
	if strings.Contains(without, "<available_skills>") {
		t.Fatalf("available_skills block must not appear without skills")
	}
}
