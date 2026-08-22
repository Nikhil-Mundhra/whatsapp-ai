package bridge

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMultiCalendar_IdenticalEventConcatenation(t *testing.T) {
	loc := time.UTC
	now := time.Date(2026, 8, 23, 10, 0, 0, 0, loc)

	start1 := now.Add(2 * time.Hour) // 12:00
	end1 := now.Add(3 * time.Hour)   // 13:00

	start2 := now.Add(5 * time.Hour) // 15:00
	end2 := now.Add(6 * time.Hour)   // 16:00

	// 1. Work Calendar has "Team Sync" at 12:00-13:00
	evWork := CalendarEvent{
		ID:         "ev-work-1",
		TenantHash: "T_MULTI",
		CalendarID: "work_cal",
		Summary:    "Team Sync",
		StartUTC:   start1,
		EndUTC:     end1,
		Status:     "confirmed",
	}

	// 2. Personal Calendar ALSO has "Team Sync" at the exact same time 12:00-13:00 (shared invite)
	evPersonal := CalendarEvent{
		ID:         "ev-pers-1",
		TenantHash: "T_MULTI",
		CalendarID: "pers_cal",
		Summary:    "Team Sync",
		StartUTC:   start1,
		EndUTC:     end1,
		Status:     "confirmed",
	}

	// 3. Side Project Calendar has a distinct event at 15:00-16:00
	evSide := CalendarEvent{
		ID:         "ev-side-1",
		TenantHash: "T_MULTI",
		CalendarID: "side_cal",
		Summary:    "Product Demo",
		StartUTC:   start2,
		EndUTC:     end2,
		Status:     "confirmed",
	}

	calNames := map[string]string{
		"work_cal": "Work Google",
		"pers_cal": "Personal iCloud",
		"side_cal": "Side Hustle",
	}

	events := []CalendarEvent{evWork, evPersonal, evSide}
	formatted := FormatCalendarAvailability(events, now, now.Add(24*time.Hour), loc, calNames)

	// Verify that "Team Sync" only appears ONCE, with concatenated labels [Work Google, Personal iCloud]
	countTeamSync := strings.Count(formatted, "Team Sync")
	if countTeamSync != 1 {
		t.Fatalf("Expected 'Team Sync' to appear exactly once due to deduplication, got %d occurrences:\n%s", countTeamSync, formatted)
	}

	if !strings.Contains(formatted, "Team Sync [Work Google, Personal iCloud]") &&
		!strings.Contains(formatted, "Team Sync [Personal iCloud, Work Google]") {
		t.Errorf("Expected concatenated calendar tags for merged event, got:\n%s", formatted)
	}

	// Verify that "Product Demo" appears with its single calendar tag
	if !strings.Contains(formatted, "Product Demo [Side Hustle]") {
		t.Errorf("Expected 'Product Demo [Side Hustle]', got:\n%s", formatted)
	}
}

type roundTripFunc func(req *http.Request) *http.Response

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req), nil
}

func TestMultiCalendar_SyncAllFeeds(t *testing.T) {
	oldClient := calendarHTTPClient
	defer func() { calendarHTTPClient = oldClient }()

	calendarHTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) *http.Response {
			var body string
			if strings.Contains(req.URL.String(), "feed1") {
				body = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:feed1_ev1\r\nSUMMARY:Work Meeting\r\nDTSTART:20260823T140000Z\r\nDTEND:20260823T150000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
			} else if strings.Contains(req.URL.String(), "feed2") {
				body = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:feed2_ev1\r\nSUMMARY:Dentist\r\nDTSTART:20260823T160000Z\r\nDTEND:20260823T170000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
			} else {
				body = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nEND:VCALENDAR\r\n"
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/calendar"}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    req,
			}
		}),
	}

	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test_multi_cal.db")
	store, err := NewMessageStore(dbPath)
	if err != nil {
		t.Fatalf("Failed to create message store: %v", err)
	}
	defer store.Close()
	defer os.Remove(dbPath)

	calendars := []CalendarFeedConfig{
		{ID: "work", Name: "Work", URL: "https://calendar.google.com/feed1.ics", Enabled: true},
		{ID: "personal", Name: "Personal", URL: "webcal://icloud.com/feed2.ics", Enabled: true},
		{ID: "disabled", Name: "Old Cal", URL: "http://invalid-disabled-url", Enabled: false},
	}

	count, err := SyncAllTenantCalendars("T_TEST", calendars, store, time.UTC)
	if err != nil {
		t.Fatalf("SyncAllTenantCalendars returned unexpected error: %v", err)
	}
	if count != 2 {
		t.Fatalf("Expected 2 total synced events, got %d", count)
	}

	// Query events across only active calendars
	windowStart := time.Date(2026, 8, 23, 0, 0, 0, 0, time.UTC)
	windowEnd := time.Date(2026, 8, 23, 23, 59, 59, 0, time.UTC)

	activeEvents, err := store.GetCalendarEventsForCalendarsInRange("T_TEST", []string{"work", "personal"}, windowStart, windowEnd)
	if err != nil {
		t.Fatalf("GetCalendarEventsForCalendarsInRange failed: %v", err)
	}
	if len(activeEvents) != 2 {
		t.Fatalf("Expected 2 active events, got %d", len(activeEvents))
	}
}

func TestCalendar_AllTemporalWindowBranches(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Kolkata")
	// Anchor on Wednesday Aug 19, 2026 at 14:30
	anchor := time.Date(2026, 8, 19, 14, 30, 0, 0, loc)

	// 1. "tomorrow"
	s1, e1, ok1 := ResolveQueryWindow("Let's meet tomorrow afternoon", anchor, loc)
	if !ok1 || s1.IsZero() || e1.IsZero() {
		t.Errorf("ResolveQueryWindow failed for tomorrow")
	}

	// 2. "today" / "tonight"
	s2, e2, ok2 := ResolveQueryWindow("Free for a quick call tonight?", anchor, loc)
	if !ok2 || s2.IsZero() || e2.IsZero() {
		t.Errorf("ResolveQueryWindow failed for tonight")
	}

	// 3. Weekday branches
	days := []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}
	for _, day := range days {
		s, e, ok := ResolveQueryWindow("Are you free on "+day+"?", anchor, loc)
		if !ok || s.IsZero() || e.IsZero() {
			t.Errorf("ResolveQueryWindow failed for weekday %s", day)
		}
	}

	// 4. "this weekend" / "weekend"
	s4, e4, ok4 := ResolveQueryWindow("Let's catch up this weekend", anchor, loc)
	if !ok4 || s4.IsZero() || e4.IsZero() {
		t.Errorf("ResolveQueryWindow failed for weekend")
	}

	// 5. Default 48-hour fallback
	s5, e5, ok5 := ResolveQueryWindow("Let's schedule something soon", anchor, nil)
	if !ok5 || s5.IsZero() || e5.IsZero() {
		t.Errorf("ResolveQueryWindow failed for default fallback")
	}
}

func TestCalendar_ParseICSTimestampBranches(t *testing.T) {
	loc, _ := time.LoadLocation("UTC")

	// 1. 8-digit date string (all-day)
	t1, isAllDay1, err1 := ParseICSTimestamp("20260825", loc)
	if err1 != nil || !isAllDay1 || t1.Day() != 25 {
		t.Errorf("ParseICSTimestamp failed on 8-digit date: %v", err1)
	}

	// 2. UTC format with Z
	t2, isAllDay2, err2 := ParseICSTimestamp("20260825T143000Z", loc)
	if err2 != nil || isAllDay2 || t2.Hour() != 14 || t2.Minute() != 30 {
		t.Errorf("ParseICSTimestamp failed on UTC format: %v", err2)
	}

	// 3. Local format without Z
	t3, isAllDay3, err3 := ParseICSTimestamp("20260825T101500", loc)
	if err3 != nil || isAllDay3 || t3.Hour() != 10 || t3.Minute() != 15 {
		t.Errorf("ParseICSTimestamp failed on local format: %v", err3)
	}

	// 4. Invalid format
	_, _, err4 := ParseICSTimestamp("invalid-timestamp-string", nil)
	if err4 == nil {
		t.Errorf("Expected error for invalid timestamp string")
	}
}

func TestCalendar_ParseICSFeedBranches(t *testing.T) {
	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:event_folded\r\nSUMMARY:Architecture \r\n Discussion\r\nDESCRIPTION:Line 1\\, part 1\r\n Line 2\r\nLOCATION:Office Room 101\r\nDTSTART:20260825T100000Z\r\nDTEND:20260825T110000Z\r\nSTATUS:CONFIRMED\r\nEND:VEVENT\r\nBEGIN:VEVENT\r\nUID:event_cancelled\r\nSUMMARY:Cancelled Event\r\nDTSTART:20260825T120000Z\r\nDTEND:20260825T130000Z\r\nSTATUS:CANCELLED\r\nEND:VEVENT\r\nBEGIN:VEVENT\r\nUID:event_no_start\r\nSUMMARY:No Start Time\r\nSTATUS:CONFIRMED\r\nEND:VEVENT\r\nBEGIN:VEVENT\r\nSUMMARY:No UID\r\nDTSTART:20260825T140000Z\r\nSTATUS:CONFIRMED\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"

	events, err := ParseICSFeed(strings.NewReader(ics), "t_hash", "cal1", nil)
	if err != nil {
		t.Fatalf("ParseICSFeed failed: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("Expected 2 events parsed (including cancelled), got %d", len(events))
	}

	if events[0].Summary != "Architecture Discussion" {
		t.Errorf("Expected folded summary to be joined, got %q", events[0].Summary)
	}
	if events[0].Location != "Office Room 101" {
		t.Errorf("Expected location 'Office Room 101', got %q", events[0].Location)
	}
}

func TestCalendar_SyncBranches(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test_sync_branches.db")
	store, _ := NewMessageStore(dbPath)
	defer store.Close()
	defer os.Remove(dbPath)

	// 1. Invalid sync parameters
	_, err := SyncTenantCalendarFeed("", "t_hash", "cal1", store, nil)
	if err == nil {
		t.Errorf("Expected error on empty feed URL")
	}

	_, err = SyncAllTenantCalendars("", nil, store, nil)
	if err == nil {
		t.Errorf("Expected error on empty tenant hash")
	}

	// 2. Empty active calendars
	count, err := SyncAllTenantCalendars("t_hash", []CalendarFeedConfig{}, store, nil)
	if err != nil || count != 0 {
		t.Errorf("Expected 0 count on empty calendars, got %d, err: %v", count, err)
	}

	// 3. HTTP 500 error branch
	oldClient := calendarHTTPClient
	defer func() { calendarHTTPClient = oldClient }()

	calendarHTTPClient = &http.Client{
		Transport: roundTripFunc(func(req *http.Request) *http.Response {
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Header:     http.Header{"Content-Type": []string{"text/plain"}},
				Body:       io.NopCloser(strings.NewReader("Server error")),
				Request:    req,
			}
		}),
	}

	_, err = SyncTenantCalendarFeed("https://error.feed.ics", "t_hash", "cal_err", store, nil)
	if err == nil {
		t.Errorf("Expected HTTP 500 error from SyncTenantCalendarFeed")
	}

	_, err = SyncAllTenantCalendars("t_hash", []CalendarFeedConfig{
		{ID: "err", Name: "Err Cal", URL: "https://error.feed.ics", Enabled: true},
	}, store, nil)
	if err == nil {
		t.Errorf("Expected error from SyncAllTenantCalendars on failed feed")
	}
}

func TestStore_CalendarEventBranches(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test_cal_branches.db")
	store, err := NewMessageStore(dbPath)
	if err != nil {
		t.Fatalf("Failed to create store: %v", err)
	}
	defer store.Close()
	defer os.Remove(dbPath)

	// 1. Empty events slice
	if err := store.SaveCalendarEvents("t1", "c1", nil); err != nil {
		t.Errorf("Expected nil error for empty events slice, got %v", err)
	}

	// 2. Save and query events
	now := time.Now().UTC()
	ev := CalendarEvent{
		ID:         "c1:ev1", // already prefixed
		TenantHash: "t1",
		CalendarID: "c1",
		Summary:    "Test Event",
		StartUTC:   now.Add(1 * time.Hour),
		EndUTC:     now.Add(2 * time.Hour),
		IsAllDay:   false,
		Status:     "confirmed",
	}
	if err := store.SaveCalendarEvents("t1", "c1", []CalendarEvent{ev}); err != nil {
		t.Fatalf("SaveCalendarEvents failed: %v", err)
	}

	// Query across all calendars
	allEvs, err := store.GetCalendarEventsInRange("t1", now, now.Add(5*time.Hour))
	if err != nil || len(allEvs) != 1 {
		t.Fatalf("Expected 1 event, got %d, err: %v", len(allEvs), err)
	}

	// 3. Clear events
	if err := store.ClearCalendarEvents("t1", "c1"); err != nil {
		t.Fatalf("ClearCalendarEvents failed: %v", err)
	}
	clearedEvs, _ := store.GetCalendarEventsInRange("t1", now, now.Add(5*time.Hour))
	if len(clearedEvs) != 0 {
		t.Errorf("Expected 0 events after clear, got %d", len(clearedEvs))
	}

	// 4. Test parseDBTime branches
	tTime := parseDBTime(now)
	if !tTime.Equal(now) {
		t.Errorf("parseDBTime(time.Time) failed")
	}
	tStr1 := parseDBTime("2026-08-22 14:30:00")
	if tStr1.Hour() != 14 || tStr1.Minute() != 30 {
		t.Errorf("parseDBTime(standard) failed: %v", tStr1)
	}
	tStr2 := parseDBTime("2026-08-22T14:30:00Z")
	if tStr2.Hour() != 14 {
		t.Errorf("parseDBTime(RFC3339) failed: %v", tStr2)
	}
	tStr3 := parseDBTime("2026-08-22T14:30:00")
	if tStr3.Hour() != 14 {
		t.Errorf("parseDBTime(ISO) failed: %v", tStr3)
	}
	tInvalid := parseDBTime(12345)
	if !tInvalid.IsZero() {
		t.Errorf("parseDBTime(invalid) should return zero time")
	}
}
