package clips

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func testNotificationRec() *Recommendation {
	return &Recommendation{
		ID:                 "0123456789abcdef01234567",
		ChannelID:          "channel-123",
		VodURL:             "https://www.twitch.tv/videos/123",
		QueueJobID:         "queue-job-123",
		ApprovedCount:      3,
		NotificationStatus: "pending",
	}
}

func testNotificationUser() *User {
	return &User{
		Name:     "Original User",
		Email:    "fallback@example.com",
		Language: "en",
		Accounts: []UserAccount{{Type: "twitch", ID: "channel-123", Name: "Original Account", Email: "original@example.com"}},
	}
}

func TestClipEmailTemplateEnglishSpanishAndFallback(t *testing.T) {
	for _, language := range []string{"en", "es", "fr"} {
		payload := RenderClipEmailPayload(RenderClipEmailInput{
			To:            "streamer@example.com",
			StreamerName:  "Streamer <&> ñ😀",
			ApprovedCount: 7,
			DashboardURL:  "https://domdimabot.com/fixture/modules/clip-recommendations",
			Language:      language,
		}, "Clips <clips@example.com>")
		if payload.From != "Clips <clips@example.com>" || len(payload.To) != 1 || payload.To[0] != "streamer@example.com" {
			t.Fatalf("payload envelope = %#v", payload)
		}
		if !utf8.ValidString(payload.HTML) || !utf8.ValidString(payload.Text) || len(payload.Text) <= 200 {
			t.Fatalf("template text invalid or too short: %d", len(payload.Text))
		}
		if !strings.Contains(payload.HTML, "https://domdimabot.com/assets/brand/mark-on-dark.png") ||
			!strings.Contains(payload.HTML, "https://domdimabot.com/assets/brand/wordmark-on-dark.png") ||
			!strings.Contains(payload.HTML, "https://discord.gg/HdubYrkPXt") ||
			strings.Contains(payload.HTML, "display:flex") ||
			strings.Contains(payload.HTML, "reply to this email") {
			t.Fatalf("template HTML contract failed for %s", language)
		}
		if !strings.Contains(payload.HTML, "modules/clip-recommendations") {
			t.Fatalf("template dashboard link missing")
		}
		if strings.Contains(payload.HTML, "<script>") || !strings.Contains(payload.HTML, "&lt;&amp;&gt; ñ😀") {
			t.Fatalf("template escaping failed: %s", payload.HTML)
		}
		if language == "es" {
			if payload.Subject != "Tus momentos para clip del VOD están listos" {
				t.Fatalf("Spanish subject = %q", payload.Subject)
			}
			if !strings.Contains(payload.HTML, "docs.domdimabot.com/es/") || !strings.Contains(payload.Text, "7 posibles momentos") {
				t.Fatalf("Spanish template copy mismatch")
			}
		} else {
			if payload.Subject != "Your VOD clip moments are ready to review" {
				t.Fatalf("English fallback subject = %q", payload.Subject)
			}
			if !strings.Contains(payload.HTML, "docs.domdimabot.com/") || !strings.Contains(payload.Text, "7 likely clip moments") {
				t.Fatalf("English template copy mismatch")
			}
		}
	}
	one := RenderClipEmailPayload(RenderClipEmailInput{
		To: "a@example.com", StreamerName: "fixture", ApprovedCount: 1,
		DashboardURL: "https://domdimabot.com/fixture/modules/clip-recommendations", Language: "en",
	}, "")
	if !strings.Contains(one.Text, "1 likely clip moment in your latest VOD") || !strings.Contains(one.Text, "likely clip moment in your latest VOD") {
		t.Fatalf("singular English copy = %s", one.Text)
	}
	if one.From != "DomDimaBot <noreply@notifications.domdimabot.com>" {
		t.Fatalf("default from = %q", one.From)
	}
}

func TestNotificationPersistsPayloadBeforeSendAndRetriesWithoutRerender(t *testing.T) {
	now := time.Date(2026, 12, 17, 1, 2, 3, 0, time.UTC)
	clock := newFakeClock(now)
	saves := make([]Recommendation, 0)
	saveCalls := 0
	var savedPayload *NotificationPayload
	renders := 0
	sendCalls := 0
	service := &NotificationService{
		Render: func(ctx context.Context, input RenderClipEmailInput) (*NotificationPayload, error) {
			renders++
			if input.To != "original@example.com" || input.StreamerName != "original-channel" || input.ApprovedCount != 3 {
				t.Fatalf("render input = %#v", input)
			}
			return RenderClipEmailPayload(input, "Clips <clips@example.com>"), nil
		},
		Send: func(ctx context.Context, payload *NotificationPayload, idempotencyKey string) (SendResult, error) {
			sendCalls++
			if idempotencyKey != "clip-recommendation-complete:queue-job-123" {
				t.Fatalf("idempotency key = %q", idempotencyKey)
			}
			if saves[len(saves)-1].NotificationStatus != "pending" || saves[len(saves)-1].NotificationPayload == nil {
				t.Fatalf("send occurred before pending snapshot persisted: %#v", saves[len(saves)-1])
			}
			if sendCalls == 1 {
				return SendResult{Error: true, Message: strings.Repeat("ñ", 2100)}, nil
			}
			return SendResult{Error: false, Message: "Sent"}, nil
		},
		Save: func(ctx context.Context, rec *Recommendation) error {
			saveCalls++
			savedPayload = rec.NotificationPayload
			copyRec := *rec
			saves = append(saves, copyRec)
			return nil
		},
		Clock:      clock,
		RetryDelay: time.Hour,
	}
	rec := testNotificationRec()
	user := testNotificationUser()
	if err := service.SendClipCompletionNotification(context.Background(), rec, user, "channel-123", "original-channel"); err != nil {
		t.Fatal(err)
	}
	if rec.NotificationStatus != "failed" || rec.NotificationLastAttempt == nil || !rec.NotificationLastAttempt.Equal(now) {
		t.Fatalf("failed notification = %#v", rec)
	}
	if utf8.RuneCountInString(rec.NotificationError) != 2000 || rec.NotificationError != strings.Repeat("ñ", 2000) {
		t.Fatalf("error truncation = %d runes", utf8.RuneCountInString(rec.NotificationError))
	}
	if rec.NotificationNextRetryAt == nil || !rec.NotificationNextRetryAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("next retry = %#v", rec.NotificationNextRetryAt)
	}
	if rec.NotifiedAt != nil || len(saves) != 2 {
		t.Fatalf("saves=%d notified=%v", len(saves), rec.NotifiedAt)
	}
	if savedPayload == nil || len(savedPayload.To) != 1 || savedPayload.To[0] != "original@example.com" {
		t.Fatalf("saved payload = %#v", savedPayload)
	}
	// Retry reuses the persisted body even after user and email changes.
	user.Email = "changed@example.com"
	user.Accounts[0].Email = "changed@example.com"
	user.Language = "es"
	rec.ApprovedCount = 99
	clock.mu.Lock()
	clock.now = now.Add(2 * time.Hour)
	clock.mu.Unlock()
	if err := service.SendClipCompletionNotification(context.Background(), rec, user, "channel-123", "changed-channel"); err != nil {
		t.Fatal(err)
	}
	if renders != 1 || sendCalls != 2 {
		t.Fatalf("renders=%d sends=%d", renders, sendCalls)
	}
	if rec.NotificationStatus != "sent" || rec.NotificationError != "" || rec.NotificationNextRetryAt != nil ||
		rec.NotifiedAt == nil || !rec.NotifiedAt.Equal(clock.Now()) {
		t.Fatalf("sent notification = %#v", rec)
	}
	if saveCalls != 4 {
		t.Fatalf("save calls = %d", saveCalls)
	}
}

func TestNotificationMissingEmailAlreadySentAndThrownDelivery(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	clock := newFakeClock(now)
	saves := 0
	service := &NotificationService{
		Render: func(ctx context.Context, input RenderClipEmailInput) (*NotificationPayload, error) {
			return RenderClipEmailPayload(input, "from@example.com"), nil
		},
		Send: func(ctx context.Context, payload *NotificationPayload, key string) (SendResult, error) {
			return SendResult{}, errors.New("Connection lost after delivery")
		},
		Save: func(ctx context.Context, rec *Recommendation) error {
			saves++
			return nil
		},
		Clock:      clock,
		RetryDelay: time.Hour,
	}
	// Already sent is a no-op.
	sentRec := testNotificationRec()
	sentRec.NotificationStatus = "sent"
	if err := service.SendClipCompletionNotification(context.Background(), sentRec, testNotificationUser(), "channel-123", "channel"); err != nil {
		t.Fatal(err)
	}
	if saves != 0 {
		t.Fatalf("sent rec saved: %d", saves)
	}
	// Missing email becomes not_required.
	missingUser := testNotificationUser()
	missingUser.Email = ""
	missingUser.Accounts[0].Email = ""
	missingRec := testNotificationRec()
	missingRec.NotificationStatus = "failed"
	missingRec.NotificationError = "Old error"
	if err := service.SendClipCompletionNotification(context.Background(), missingRec, missingUser, "channel-123", "channel"); err != nil {
		t.Fatal(err)
	}
	if missingRec.NotificationStatus != "not_required" || missingRec.NotifiedAt != nil ||
		missingRec.NotificationError != "" || missingRec.NotificationNextRetryAt != nil ||
		missingRec.NotificationLastAttempt == nil || !missingRec.NotificationLastAttempt.Equal(now) {
		t.Fatalf("not_required rec = %#v", missingRec)
	}
	if saves != 1 {
		t.Fatalf("not required saves = %d", saves)
	}
	// Thrown send leaves pending and retries with the snapshot even if email is removed.
	rec := testNotificationRec()
	if err := service.SendClipCompletionNotification(context.Background(), rec, testNotificationUser(), "channel-123", "channel"); err == nil || !strings.Contains(err.Error(), "Connection lost") {
		t.Fatalf("thrown send error = %v", err)
	}
	if rec.NotificationStatus != "pending" || rec.NotificationPayload == nil {
		t.Fatalf("thrown send state = %#v", rec)
	}
	retryUser := testNotificationUser()
	retryUser.Email = ""
	retryUser.Accounts[0].Email = ""
	service.Send = func(ctx context.Context, payload *NotificationPayload, key string) (SendResult, error) {
		if payload == nil || len(payload.To) != 1 || payload.To[0] != "original@example.com" || key != "clip-recommendation-complete:queue-job-123" {
			t.Fatalf("retry payload/key = %#v %q", payload, key)
		}
		return SendResult{Error: false, Message: "Sent"}, nil
	}
	service.Render = func(ctx context.Context, input RenderClipEmailInput) (*NotificationPayload, error) {
		t.Fatal("retry must not render again")
		return nil, nil
	}
	if err := service.SendClipCompletionNotification(context.Background(), rec, retryUser, "channel-123", "channel"); err != nil {
		t.Fatal(err)
	}
	if rec.NotificationStatus != "sent" {
		t.Fatalf("retried status = %q", rec.NotificationStatus)
	}
}

func TestNotificationSaveAndRenderErrorsPropagate(t *testing.T) {
	now := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	saveErr := errors.New("Snapshot save failed")
	saveCalls := 0
	service := &NotificationService{
		Render: func(ctx context.Context, input RenderClipEmailInput) (*NotificationPayload, error) {
			return RenderClipEmailPayload(input, "from@example.com"), nil
		},
		Send: func(ctx context.Context, payload *NotificationPayload, key string) (SendResult, error) {
			t.Fatal("must persist snapshot before sending")
			return SendResult{}, nil
		},
		Save: func(ctx context.Context, rec *Recommendation) error {
			saveCalls++
			return saveErr
		},
		Clock: newFakeClock(now),
	}
	rec := testNotificationRec()
	if err := service.SendClipCompletionNotification(context.Background(), rec, testNotificationUser(), "channel-123", "channel"); !errors.Is(err, saveErr) {
		t.Fatalf("save error = %v", err)
	}
	if saveCalls != 1 {
		t.Fatalf("save calls = %d", saveCalls)
	}
	renderService := &NotificationService{
		Render: func(ctx context.Context, input RenderClipEmailInput) (*NotificationPayload, error) {
			return nil, errors.New("Render failed")
		},
		Send: func(ctx context.Context, payload *NotificationPayload, key string) (SendResult, error) {
			t.Fatal("must not send after render error")
			return SendResult{}, nil
		},
		Save: func(ctx context.Context, rec *Recommendation) error {
			t.Fatal("must not save after render error")
			return nil
		},
		Clock: newFakeClock(now),
	}
	if err := renderService.SendClipCompletionNotification(context.Background(), testNotificationRec(), testNotificationUser(), "channel-123", "channel"); err == nil || err.Error() != "Render failed" {
		t.Fatalf("render error = %v", err)
	}
}

func TestNotificationDashboardURLEncodesChannelAndFallsBackStreamer(t *testing.T) {
	received := RenderClipEmailInput{}
	service := &NotificationService{
		Render: func(ctx context.Context, input RenderClipEmailInput) (*NotificationPayload, error) {
			received = input
			return RenderClipEmailPayload(input, "from@example.com"), nil
		},
		Send: func(ctx context.Context, payload *NotificationPayload, key string) (SendResult, error) {
			return SendResult{Error: false, Message: "Sent"}, nil
		},
		Save:  func(ctx context.Context, rec *Recommendation) error { return nil },
		Clock: newFakeClock(time.Now()),
	}
	user := &User{Name: "Owner", Email: "user@example.com", Language: "es", Accounts: []UserAccount{{Type: "twitch", ID: "channel-id", Email: ""}}}
	rec := testNotificationRec()
	if err := service.SendClipCompletionNotification(context.Background(), rec, user, "channel-id", "canal ñ😀"); err != nil {
		t.Fatal(err)
	}
	if received.StreamerName != "canal ñ😀" || received.Subject != "Tus momentos para clip del VOD están listos" ||
		received.DashboardURL != "https://domdimabot.com/canal%20%C3%B1%F0%9F%98%80/modules/clip-recommendations" {
		t.Fatalf("render input = %#v", received)
	}
	if rec.NotificationPayload == nil || len(rec.NotificationPayload.To) != 1 || rec.NotificationPayload.To[0] != "user@example.com" {
		t.Fatalf("payload = %#v", rec.NotificationPayload)
	}
}
