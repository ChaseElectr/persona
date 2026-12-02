package recording

import (
	"context"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// When MeetingRoomMachineID points to a non-hub computer, both the meeting room and the post-meeting follow-up
// launch on that computer while the main assistant stays on MachineID.
func TestMeetingRoomAndFollowupUseDedicatedMachine(t *testing.T) {
	r := newRoomFixture(t)
	r.f.mu.Lock()
	r.f.sessions["workstation"] = nil
	r.f.devices = []Device{
		{ID: "server", Name: "Server", Online: true, Reachable: true},
		{ID: "workstation", Name: "Workstation", Online: true, Reachable: true},
	}
	r.f.mu.Unlock()

	r.s.mu.Lock()
	r.s.set.MeetingRoomMachineID = "workstation"
	r.s.mu.Unlock()

	sid := r.roomUp(meetingRec, "participant")
	r.f.mu.Lock()
	var preparedOn, sentOn []string
	for _, c := range r.f.calls {
		switch c.Method {
		case DeviceAssistantGuestPrepare:
			preparedOn = append(preparedOn, c.Device)
		case DeviceAssistantSend:
			sentOn = append(sentOn, c.Device)
		}
	}
	r.f.mu.Unlock()
	if len(preparedOn) != 1 || preparedOn[0] != "workstation" {
		t.Fatalf("prepared on %v, want [workstation]", preparedOn)
	}
	if len(sentOn) != 1 || sentOn[0] != "workstation" {
		t.Fatalf("room started on %v, want [workstation]", sentOn)
	}
	m := r.meeting(meetingRec)
	if m.Room == nil || m.Room.MachineID != "workstation" || m.Room.SessionID != sid {
		t.Fatalf("room = %+v, want machine workstation session %s", m.Room, sid)
	}
	if rec, ok, err := r.s.roomOf(context.Background(), "workstation", sid); err != nil || !ok || rec != meetingRec {
		t.Fatalf("roomOf(workstation, %s) = (%q, %v, %v)", sid, rec, ok, err)
	}

	// End the meeting with transcript material so a post-meeting follow-up can start.
	r.upload(meetingRec, 2, map[string]any{
		"room":     map[string]any{"attendance": "participant"},
		"ended_at": "2026-04-01T10:30:00Z",
		"complete": true,
		"segments": []map[string]any{{"start": 0, "end": 9, "text": "Alice: let's ship the release tomorrow."}},
	})
	r.f.mu.Lock()
	r.f.sessions["workstation"] = []proto.Session{{MachineID: "workstation", SessionID: sid, Assistant: true, Status: proto.StatusIdle}}
	r.f.mu.Unlock()
	r.look(meetingRec)

	out := r.do(http.MethodPost, "/api/v1/recordings/"+meetingRec+"/followup", "", `{"id":"44444444-4444-4444-8444-444444444444","text":"Summarize action items"}`, http.StatusOK)
	followup, _ := out["followup"].(map[string]any)
	if out["created"] != true || followup["machine_id"] != "workstation" || followup["session_id"] == "" {
		t.Fatalf("followup = %+v, want created on workstation", out)
	}
	r.f.mu.Lock()
	sentOn = nil
	for _, c := range r.f.calls {
		if c.Method == DeviceAssistantSend {
			sentOn = append(sentOn, c.Device)
		}
	}
	r.f.mu.Unlock()
	if len(sentOn) < 2 || sentOn[len(sentOn)-1] != "workstation" {
		t.Fatalf("followup sent on %v, want workstation", sentOn)
	}
}
