package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-meta/pkg/messagix/bloks"
	"go.mau.fi/mautrix-meta/pkg/messagix/httpclient"
	"go.mau.fi/mautrix-meta/pkg/messagix/loginerrors"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"
	"go.mau.fi/util/l10n"
	"maunium.net/go/mautrix/bridgev2"
)

// fakeFlow plays back what Instagram asks, and notes the answers.
type fakeFlow struct {
	turns   []turn
	got     []map[string]string
	backs   int
	restart int

	listening time.Duration
	listened  int
	session   *types.InstagramNativeSession
}

type turn struct {
	step *bridgev2.LoginStep
	err  error
	wait bool // For an approval that comes only when the test says so, or never.
}

func (f *fakeFlow) Do(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	f.got = append(f.got, maps.Clone(input))
	next := f.turns[0]
	f.turns = f.turns[1:]
	if next.wait {
		<-ctx.Done()
		return nil, bridgev2.ErrLoginStepCancelled
	}
	return next.step, next.err
}

func (f *fakeFlow) Back(context.Context) error             { f.backs++; return nil }
func (f *fakeFlow) Listening() time.Duration               { return f.listening }
func (f *fakeFlow) Listen(context.Context) bool            { f.listened++; return f.listened == 3 }
func (f *fakeFlow) Restart()                               { f.restart++ }
func (f *fakeFlow) Session() *types.InstagramNativeSession { return f.session }

func ask(id, field string, options ...string) *bridgev2.LoginStep {
	kind := bridgev2.LoginInputFieldType2FACode
	if len(options) > 0 {
		kind = bridgev2.LoginInputFieldTypeSelect
	}
	return &bridgev2.LoginStep{
		Type: bridgev2.LoginStepTypeUserInput, StepID: "fi.mau.meta.instagram.caa." + id,
		UserInputParams: &bridgev2.LoginUserInputParams{Fields: []bridgev2.LoginInputDataField{
			{ID: field, Type: kind, Options: bridgev2.UnlocalizedOptions(options...)},
		}},
	}
}

func saying(step *bridgev2.LoginStep, text string, canCancel bool) *bridgev2.LoginStep {
	step.Instructions = l10n.Unlocalized(text)
	if step.UserInputParams != nil {
		step.UserInputParams.CanCancel = canCancel
	}
	return step
}

func approval(canCancel bool) *bridgev2.LoginStep {
	return &bridgev2.LoginStep{
		Type: bridgev2.LoginStepTypeDisplayAndWait, StepID: "fi.mau.meta.instagram.caa.afad_wait", Instructions: l10n.Unlocalized("Check your iPhone"),
		DisplayAndWaitParams: &bridgev2.LoginDisplayAndWaitParams{CanCancel: canCancel},
	}
}

var done = turn{}
var signedIn = &types.InstagramNativeSession{Authorization: "Bearer IGT:2:abc", UserID: "7", Username: "ana"}

type talk struct {
	t       *testing.T
	flow    *fakeFlow
	answers chan Answer
	lines   *bufio.Scanner
	logs    []string
}

func start(t *testing.T, turns ...turn) *talk {
	reader, writer := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	flow := &fakeFlow{turns: turns, session: signedIn}
	answers := make(chan Answer)
	login := &Login{flow: flow, teller: &Teller{out: json.NewEncoder(writer), secrets: []string{"ana", "secret-pw"}}, answers: answers, username: "ana"}
	go func() {
		_ = login.Run(ctx, Start{Username: "ana", Password: "secret-pw"})
		_ = writer.Close()
	}()
	return &talk{t: t, flow: flow, answers: answers, lines: bufio.NewScanner(reader)}
}

func (k *talk) next() Message {
	k.t.Helper()
	for k.lines.Scan() {
		var message Message
		if err := json.Unmarshal(k.lines.Bytes(), &message); err != nil {
			k.t.Fatal(err)
		}
		if message.Log == "" {
			return message
		}
		k.logs = append(k.logs, message.Log)
	}
	k.t.Fatal("it ended without another message")
	return Message{}
}

func (k *talk) question(kind string) *Question {
	k.t.Helper()
	message := k.next()
	if message.Step == nil || message.Step.Kind != kind {
		k.t.Fatalf("wanted %s, got %+v %+v", kind, message.Step, message.Error)
	}
	return message.Step
}

func (k *talk) finished() {
	k.t.Helper()
	if message := k.next(); message.Session == nil || message.Session.UserID != "7" || message.App.UserAgent == "" {
		k.t.Fatalf("not finished: %+v %+v", message.Step, message.Error)
	}
}

func (k *talk) failed(code string) *Problem {
	k.t.Helper()
	message := k.next()
	if message.Error == nil || message.Error.Code != code {
		k.t.Fatalf("wanted the error %s, got %+v %+v", code, message.Step, message.Error)
	}
	return message.Error
}

func (k *talk) gave(turn int, want map[string]string) {
	k.t.Helper()
	if !maps.Equal(k.flow.got[turn], want) {
		k.t.Fatalf("answer %d was %v", turn, k.flow.got[turn])
	}
}

func TestPasswordAlone(t *testing.T) {
	k := start(t, done)
	k.finished()
	k.gave(0, map[string]string{"username": "ana", "password": "secret-pw"})
}

func TestChoosingATextMessageAndAWrongCode(t *testing.T) {
	k := start(t,
		turn{step: ask("mfa_type", "mfatype", "Notification on another device", "Text message")},
		turn{step: saying(ask("sms", "sms_code"), "Enter the code we sent to +1 *** 42", true)},
		turn{step: saying(ask("sms", "sms_code"), "Instagram rejected that code. Enter the code we sent to +1 *** 42", true)},
		done,
	)
	if q := k.question("choose"); len(q.Options) != 2 || q.Text != "" {
		t.Fatalf("%+v", q)
	}
	k.answers <- Answer{Choice: "Something else"} // Ignored.
	k.answers <- Answer{Choice: "Text message"}
	if q := k.question("code"); !q.Another || q.Resend || q.Error != "" || !strings.HasSuffix(q.Text, "42") {
		t.Fatalf("%+v", q)
	}
	k.answers <- Answer{Code: "000000"}
	if q := k.question("code"); q.Error != "Instagram rejected that code" || strings.Contains(q.Text, "rejected") {
		t.Fatalf("%+v", q)
	}
	k.answers <- Answer{Code: "123456"}
	k.finished()
	k.gave(1, map[string]string{"mfatype": "Text message"})
	k.gave(3, map[string]string{"sms_code": "123456"})
}

func TestTheScreenThatAsksWhatToDoIsOneCodeQuestion(t *testing.T) {
	options := []string{enterCode, newCode, anotherWay}
	k := start(t,
		turn{step: saying(ask("code_action", "code_action", options...), "Check your email", false)},
		turn{step: saying(ask("otp_code", "otp_code"), "Instagram rejected that code. Check your email", true)},
		turn{step: saying(ask("otp_code", "otp_code"), "Instagram is sending a new code. Check your email", true)},
		turn{step: ask("mfa_type", "mfatype", "Email", "Text message")},
		turn{step: ask("sms", "sms_code")},
		done,
	)
	if q := k.question("code"); !q.Resend || !q.Another || q.Options != nil || q.Text != "Check your email" {
		t.Fatalf("%+v", q)
	}
	k.answers <- Answer{Code: "000000"}
	if q := k.question("code"); !q.Resend || !q.Another || q.Error == "" {
		t.Fatalf("%+v", q)
	}
	k.answers <- Answer{Action: "resend"}
	if q := k.question("code"); q.Error != "" || q.Text != "Instagram is sending a new code. Check your email" {
		t.Fatalf("%+v", q)
	}
	k.answers <- Answer{Action: "another"}
	k.question("choose")
	k.answers <- Answer{Choice: "Text message"}
	if q := k.question("code"); q.Resend || q.Another {
		t.Fatalf("offers of an earlier screen: %+v", q)
	}
	k.answers <- Answer{Code: "123456"}
	k.finished()
	k.gave(1, map[string]string{"code_action": enterCode, "otp_code": "000000"})
	k.gave(2, map[string]string{"code_action": newCode})
	k.gave(3, map[string]string{"code_action": anotherWay})
	if k.flow.backs != 2 {
		t.Fatalf("went back %d times", k.flow.backs)
	}
}

func TestAnApprovalContinuesByItself(t *testing.T) {
	k := start(t, turn{step: approval(false)}, turn{err: fmt.Errorf("AFAD callback: %w", httpclient.ErrRequestFailed)}, done)
	if q := k.question("approve"); q.Text != "Check your iPhone" || q.Another {
		t.Fatalf("%+v", q)
	}
	k.finished()
}

func TestAnotherWayInsteadOfAnApproval(t *testing.T) {
	k := start(t, turn{step: approval(true)}, turn{wait: true}, turn{step: ask("mfa_type", "mfatype", "Email", "Notification")}, done)
	k.question("approve")
	k.answers <- Answer{Action: "another"}
	k.question("choose")
	k.answers <- Answer{Choice: "Email"}
	k.finished()
	if k.flow.backs != 1 {
		t.Fatal("it didn't go back")
	}
}

func TestAnApprovalCountsWhileAnotherQuestionIsShown(t *testing.T) {
	k := start(t, turn{step: approval(true)}, turn{wait: true}, turn{step: ask("mfa_type", "mfatype", "Email", "Notification")}, done)
	k.question("approve")
	k.flow.listening = time.Millisecond
	k.answers <- Answer{Action: "another"}
	k.question("choose")
	k.finished()
	k.gave(3, map[string]string{})
}

func TestADeniedApproval(t *testing.T) {
	k := start(t, turn{step: approval(false)}, turn{err: fmt.Errorf("AFAD callback: %w", loginerrors.AFADStopped)})
	k.question("approve")
	k.failed("not_approved")
}

func TestAWrongPasswordInAMessage(t *testing.T) {
	form := ask("email_password", "username")
	k := start(t, turn{step: saying(ask("dialog", "dialog_action", "Forgot password?", "Try again"), "Incorrect password\n\nCheck it.", false)}, turn{step: form}, done)
	if q := k.question("credentials"); q.Error != "Incorrect password Check it." {
		t.Fatalf("%+v", q)
	}
	k.answers <- Answer{Username: "ana.b", Password: "better"}
	k.finished()
	k.gave(1, map[string]string{"dialog_action": "Try again"})
	k.gave(2, map[string]string{"username": "ana.b", "password": "better"})
}

func TestAWrongPasswordInAShortMessage(t *testing.T) {
	k := start(t, turn{err: fmt.Errorf("processing: %w", toast("Your password is wrong."))}, turn{step: ask("email_password", "username")}, done)
	if q := k.question("credentials"); q.Error != "Your password is wrong" {
		t.Fatalf("%+v", q)
	}
	k.answers <- Answer{Username: "ana", Password: "better"}
	k.finished()
}

// toast makes the library's error, whose text can't be set from outside, by running the script that shows one.
func toast(text string) error {
	var made bloks.ToastError
	value := any(&made)
	setEmbedded(value, errors.New(text))
	return made
}

func TestOnlyThePasswordIsAskedAgain(t *testing.T) {
	step := ask("password", "password")
	step.Instructions = l10n.Message{Key: "x.password_error.instructions", Params: l10n.Params{"error": l10n.Unlocalized("Instagram rejected that login")}}
	k := start(t, turn{step: step}, turn{step: ask("password", "password")}, done)
	if q := k.question("credentials"); q.Error != "Instagram rejected that login" || q.Text != "" {
		t.Fatalf("%+v", q)
	}
	k.answers <- Answer{Username: "Ana", Password: "two"}
	k.question("credentials")
	k.answers <- Answer{Username: "ben", Password: "three"}
	k.finished()
	k.gave(1, map[string]string{"password": "two"})
	k.gave(2, map[string]string{"username": "ben", "password": "three"})
	if k.flow.restart != 1 {
		t.Fatal("another account needs a new login")
	}
}

func TestAMessageThatNeedsADecisionIsShown(t *testing.T) {
	k := start(t, turn{step: saying(ask("dialog", "dialog_action", "Save", "Not now"), "Save your login?", false)}, done)
	if q := k.question("choose"); q.Text != "Save your login?" {
		t.Fatalf("%+v", q)
	}
	k.answers <- Answer{Choice: "Not now"}
	k.finished()
}

func TestTheTypedAccountIsPickedAmongSeveral(t *testing.T) {
	step := ask("x", "account", "shop", "Ana")
	step.StepID = "fi.mau.meta.instagram.account_manager"
	k := start(t, turn{step: step}, done)
	k.finished()
	k.gave(1, map[string]string{"account": "Ana"})
}

func TestACaptchaIsShown(t *testing.T) {
	step := ask("captcha", "captcha_code")
	step.UserInputParams.Attachments = []*bridgev2.LoginUserInputAttachment{{Content: []byte("PNG"), Info: bridgev2.LoginUserInputAttachmentInfo{MimeType: "image/png"}}}
	k := start(t, turn{step: step}, done)
	if q := k.question("puzzle"); q.Image != "data:image/png;base64,UE5H" {
		t.Fatalf("%+v", q)
	}
	k.answers <- Answer{Code: "x7y"}
	k.finished()
	k.gave(1, map[string]string{"captcha_code": "x7y"})
}

func TestHowProblemsAreCalled(t *testing.T) {
	recaptcha := &bridgev2.LoginStep{Type: bridgev2.LoginStepTypeCookies, StepID: "fi.mau.meta.instagram.caa.recaptcha"}
	for want, given := range map[string]turn{
		"puzzle": {step: recaptcha}, "limited": {err: fmt.Errorf("x: %w", httpclient.ErrRateLimited)}, "locked": {err: httpclient.ErrAccountSuspended},
		"check_app": {err: loginerrors.AccountRecovery("Instagram")}, "passkey": {err: loginerrors.MandatoryPasskey}, "google": {err: loginerrors.MandatoryOAuth},
		"no_way": {err: loginerrors.NoSupportedMFA}, "no_sms": {err: loginerrors.NoSMSAvailable}, "unreachable": {err: fmt.Errorf("x: %w", httpclient.ErrRequestFailed)},
		"unknown_screen": {err: errors.New("unexpected new screen com.bloks.www.something.new")}, "unknown": {err: errors.New("odd")},
	} {
		t.Run(want, func(t *testing.T) { start(t, given).failed(want) })
	}
}

func TestLogsHoldNothingPrivate(t *testing.T) {
	var out bytes.Buffer
	teller := &Teller{out: json.NewEncoder(&out), secrets: []string{"ana", "secret-pw"}}
	teller.Hide("493021")
	kept := teller.Clean("unexpected new screen com.bloks.www.two_step_verification.enter_sms_code in enter-email-and-password-on-page")
	if strings.Contains(kept, "…") {
		t.Fatal(kept)
	}
	for _, text := range []string{
		`Get "https://i.instagram.com/x?token=1": proxy http://user:pw@1.2.3.4:80 refused`, "code 493021", "sent to a***@gmail.com", "sent to +1 (415) 555-0142",
		"Bearer IGT:2:eyJkc191c2VyX2lkIjoiNyJ9eyJkc191c2VyX2lkIjoiNyJ9", "wrong password for ana: secret-pw",
	} {
		clean := teller.Clean(text)
		for _, bad := range []string{"token=1", "user:pw", "493021", "gmail", "555", "eyJ", "ana", "secret-pw"} {
			if strings.Contains(clean, bad) {
				t.Errorf("%q became %q", text, clean)
			}
		}
	}
	log := zerolog.New(&Journal{teller})
	log.Info().Str("mfatype", "Text to +1 415").Msg("Picked MFA method from MFA selection page")
	log.Debug().Str("old_state", "a_page").Str("new_state", "b_page").Str("extra", "hidden").Msg("Transitioned login step")
	log.Debug().Str("rpc", "com.bloks.www.poll").Msg("Invoking RPC from Bloks")
	log.Debug().Str("rpc", "com.bloks.www.poll").Msg("Invoking RPC from Bloks")
	want := `{"log":"Transitioned login step | old_state: a_page | new_state: b_page"}` + "\n" + `{"log":"Invoking RPC from Bloks | rpc: com.bloks.www.poll"}` + "\n"
	if out.String() != want {
		t.Fatal(out.String())
	}
}

func TestItEndsWhenWhoeverStartedItIsGone(t *testing.T) {
	reader, writer := io.Pipe()
	ended := make(chan error, 1)
	go func() { ended <- run(context.Background(), reader, io.Discard) }()
	_, _ = writer.Write([]byte(`{"username":"ana","password":"x","proxy":"http://127.0.0.1:1"}` + "\n"))
	_ = writer.Close()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("still running")
	}
}
