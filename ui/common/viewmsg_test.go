package common

import "testing"

func TestViewMessagesFor(t *testing.T) {
	if !(ActivateViewMsg{}).For(ViewGlobal) || !(DeactivateViewMsg{}).For(ViewHome) {
		t.Error("an untargeted message should reach every view")
	}
	if !(ActivateViewMsg{View: ViewHome}).For(ViewHome) {
		t.Error("a targeted message should reach its view")
	}
	if (ActivateViewMsg{View: ViewHome}).For(ViewGlobal) || (DeactivateViewMsg{View: ViewGlobal}).For(ViewHome) {
		t.Error("a targeted message must not reach other views")
	}
}
