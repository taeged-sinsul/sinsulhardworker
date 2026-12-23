package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"sinsulhardworker/internal/connector/flow"
)

// Local only. sync_state values are stripped from S3 upload snapshots and
// never enter the PB outbox. No work item or completion record is created.
type MeetingReminder struct {
	Rule flow.MeetingRule
	Sent map[string]time.Time
}

func (s *Store) MeetingReminder() (MeetingReminder, error) {
	var state MeetingReminder
	raw, err := s.state("meeting_reminder")
	if errors.Is(err, sql.ErrNoRows) || (err == nil && raw == "") {
		return state, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &state)
	}
	return state, err
}

func (s *Store) SaveMeetingReminder(state MeetingReminder) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("INSERT INTO sync_state(key,value) VALUES('meeting_reminder',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", string(raw))
	return err
}
