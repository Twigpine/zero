package tui

import (
	"testing"
)

func TestSubchatEnterAndExit(t *testing.T) {
	var s subchatState
	if s.active {
		t.Error("subchat should start inactive")
	}

	// enter with nil store should return an error message
	errMsg := s.enter(nil, "s1", "worker · task", scrollPlace{offset: 5, bodyLines: 90})
	if errMsg == "" {
		t.Error("enter with nil store should return error message")
	}

	// exit when not active returns the end of the chat
	if place := s.exit(); place != (scrollPlace{}) {
		t.Errorf("exit when inactive should return the end of the chat, got %+v", place)
	}
}

func TestSubchatExitRestoresScrollOffset(t *testing.T) {
	var s subchatState
	// Simulate entering with a saved offset
	s.active = true
	s.childSessionID = "s1"
	s.childSessionTitle = "test"
	saved := scrollPlace{offset: 42, bodyLines: 90, width: 80}
	s.parentPlace = saved

	if place := s.exit(); place != saved {
		t.Errorf("exit should return the saved place %+v, got %+v", saved, place)
	}
	if s.active {
		t.Error("subchat should be inactive after exit")
	}
	if s.childSessionID != "" {
		t.Error("childSessionID should be cleared after exit")
	}
}

func TestRenderSubchatNavBar(t *testing.T) {
	got := renderSubchatNavBar("worker · fix tests", 80)
	if got == "" {
		t.Fatal("nav bar should not be empty")
	}

	// Empty title should still render
	got2 := renderSubchatNavBar("", 80)
	if got2 == "" {
		t.Fatal("nav bar should not be empty even with no title")
	}
}
