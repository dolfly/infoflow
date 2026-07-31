package main

import (
	"context"
	"strings"
	"time"

	infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
	botcalendar "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/calendar"
	botmeeting "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/meeting"
)

func approvedSmokeInvitees(value string) []string {
	seen := map[string]bool{}
	var out []string
	for _, item := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\t' }) {
		item = emailValue(item)
		if item != "" && !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

func runBotCalendar(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) result {
	r := baseResult(c, env.runID, "blocked", "not_required", "missing_approved_calendar_anchor")
	if env.botCalendarID == "" || env.safeCalendarUser == "" {
		return r
	}
	if !env.allowBotMutation {
		r.Evidence = evidence("sdk_public_bot_calendar", "mutation_gate_required")
		return r
	}
	start := now().Add(30 * time.Minute)
	req := botcalendar.EventRequest{CalendarID: env.botCalendarID, Subject: safeMessage("bot-calendar", now()), Start: start.Unix(), End: start.Add(10 * time.Minute).Unix(), StartTimeZone: "Asia/Shanghai", EndTimeZone: "Asia/Shanghai", Attendees: []botcalendar.Attendee{{Email: env.safeCalendarUser}}, Conference: &botcalendar.ConferenceConfig{BZType: 1, AutoRecord: 1, AutoAIGC: 1}}
	created, err := client.Bot.Calendar.CreateEvent(ctx, req)
	if err != nil {
		r.Status = "failed"
		r.Evidence = failureEvidence("sdk_public_bot_calendar", err)
		return r
	}
	eventID := created.EventID
	if eventID == "" {
		r.Evidence = evidence("sdk_public_bot_calendar", "created_event_id_not_observed")
		return r
	}
	sleep(env.interval)
	_, getErr := client.Bot.Calendar.GetEvent(ctx, botcalendar.EventRequest{CalendarID: env.botCalendarID, EventID: eventID})
	sleep(env.interval)
	req.EventID = eventID
	req.Subject += " updated"
	_, updateErr := client.Bot.Calendar.UpdateEvent(ctx, req)
	sleep(env.interval)
	_, busyErr := client.Bot.Calendar.GetFreeBusy(ctx, botcalendar.FreeBusyRequest{StartTime: start.Unix(), EndTime: start.Add(time.Hour).Unix(), Emails: []string{env.safeCalendarUser}})
	_, deleteErr := client.Bot.Calendar.DeleteEvent(ctx, botcalendar.EventRequest{CalendarID: env.botCalendarID, EventID: eventID})
	r.CleanupStatus = "completed"
	r.Status = "passed"
	for _, callErr := range []error{getErr, updateErr, busyErr, deleteErr} {
		if callErr != nil {
			r.Status = "failed"
			r.Evidence = failureEvidence("sdk_public_bot_calendar", callErr)
			break
		}
	}
	if r.Evidence == nil {
		r.Evidence = evidence("sdk_public_bot_calendar", "created_updated_read_deleted")
	}
	return r
}

func runBotMeeting(ctx context.Context, client *infoflow.Client, env environment, c smokeCase, now func() time.Time, sleep func(time.Duration)) result {
	r := baseResult(c, env.runID, "blocked", "automatic_end_expected", "mutation_gate_required")
	if !env.allowBotMutation {
		r.Evidence = evidence("sdk_public_bot_meeting", "mutation_gate_required")
		return r
	}
	if len(env.botMeetingInvitees) < 2 {
		r.Evidence = evidence("sdk_public_bot_meeting", "missing_two_approved_meeting_invitees")
		return r
	}
	if env.botMeetingGroupID <= 0 {
		r.Evidence = evidence("sdk_public_bot_meeting", "missing_approved_meeting_group_id")
		return r
	}
	created, err := client.Bot.Meeting.CallMeeting(ctx, botmeeting.CallRequest{Subject: safeMessage("bot-meeting", now()), InviteUsers: env.botMeetingInvitees})
	if err != nil {
		r.Status = "failed"
		r.CleanupStatus = "not_required"
		r.Evidence = failureEvidence("sdk_public_bot_meeting", err)
		return r
	}
	if strings.TrimSpace(created.CID) == "" {
		r.Evidence = evidence("sdk_public_bot_meeting", "created_cid_not_observed")
		return r
	}
	sleep(env.interval)
	_, inviteErr := client.Bot.Meeting.BatchInvite(ctx, botmeeting.BatchInviteRequest{CID: created.CID, InviteUsers: env.botMeetingInvitees})
	_, asrErr := client.Bot.Meeting.FetchASR(ctx, botmeeting.CIDRequest{CID: created.CID})
	_, aigcErr := client.Bot.Meeting.FetchAIGC(ctx, botmeeting.AIGCRequest{CID: created.CID})
	_, linkErr := client.Bot.Meeting.FetchLinkInfo(ctx, botmeeting.CIDRequest{CID: created.CID})
	_, groupErr := client.Bot.Meeting.JoinGroup(ctx, botmeeting.JoinGroupRequest{GroupID: env.botMeetingGroupID})
	r.CleanupStatus = "automatic_end_expected"
	r.Status = "passed"
	r.Evidence = evidence("sdk_public_bot_meeting", "created_and_read_artifacts")
	for _, callErr := range []error{inviteErr, asrErr, aigcErr, linkErr, groupErr} {
		if callErr != nil {
			r.Status = "failed"
			r.Evidence = failureEvidence("sdk_public_bot_meeting", callErr)
			break
		}
	}
	return r
}
