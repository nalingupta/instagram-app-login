package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.mau.fi/mautrix-meta/pkg/instameow"
	"go.mau.fi/mautrix-meta/pkg/messagix/bloks"
	"go.mau.fi/mautrix-meta/pkg/messagix/httpclient"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"
	"go.mau.fi/util/l10n"
	"maunium.net/go/mautrix/bridgev2"
)

const (
	stepPrefix = "fi.mau.meta.instagram."
	enterCode  = "Enter code"
	newCode    = "Get a new code"
	anotherWay = "Try another way"

	maxAutomatic = 10 // Questions in a row that are answered without the user.
	maxLostPolls = 5  // While waiting for an approval, the connection may fail this often in a row.
)

// What the library puts before Instagram's own words when something was wrong.
var knownErrors = []string{
	"Instagram rejected that code",
	"That code was not sent to Instagram; please try again",
	"Instagram didn't confirm that it sent a new code. Check for a message before requesting another",
	"Instagram didn't offer another way to confirm it's you",
	"Instagram did not advance to another verification method",
	"Instagram rejected that method",
}

const codeIsComing = "Instagram is sending a new code"

var (
	dismiss  = regexp.MustCompile(`(?i)^(ok|okay|got it|try again|dismiss|close|cancel)$`)
	recovery = regexp.MustCompile(`(?i)forgot|reset|find (your|my) account|get help|sign up|create|learn more`)
)

// Flow is Instagram's app login. A step of nil without an error means that it is done.
type Flow interface {
	Do(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error)
	Back(ctx context.Context) error // "Try another way" on the screen shown.
	Restart()
	Listening() time.Duration        // How often to ask about an approval while another question is shown. 0 if there is none.
	Listen(ctx context.Context) bool // Asks once. Whether the login has moved on.
	Session() *types.InstagramNativeSession
}

// Question is what the user has to answer now.
type Question struct {
	Kind    string   `json:"kind"` // credentials | choose | code | puzzle | approve
	Name    string   `json:"name"` // Which of Instagram's screens it is.
	Text    string   `json:"text,omitempty"`
	Error   string   `json:"error,omitempty"`
	Options []string `json:"options,omitempty"`
	Another bool     `json:"another,omitempty"`
	Resend  bool     `json:"resend,omitempty"`
	Image   string   `json:"image,omitempty"` // A data URL.

	field string // What the library calls the answer.
}

// Login turns the library's steps into questions, and the user's answers into the library's input.
type Login struct {
	flow     Flow
	teller   *Teller
	answers  <-chan Answer
	username string

	resend, another bool   // Offered on the screen where the code is typed. The library asks for these before the code.
	carried         string // What a message said that was closed, for the question after it.
}

// Run ends when the login is done, has failed, or whoever started it is gone.
func (l *Login) Run(ctx context.Context, start Start) (err error) {
	defer func() {
		if problem := recover(); problem != nil {
			err = fmt.Errorf("%v", problem)
			l.teller.Tell(Message{Error: &Problem{Code: "internal", Detail: l.teller.Clean(err.Error())}})
		}
	}()
	input := map[string]string{}
	if start.Password != "" {
		input = map[string]string{"username": start.Username, "password": start.Password}
	}
	step, err := l.do(ctx, input)
	automatic := 0
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			var toast bloks.ToastError
			if _, sent := input["password"]; !sent || !errors.As(err, &toast) || describe(err) != "unknown" {
				problem := l.problem(err)
				l.teller.Tell(Message{Error: &problem})
				return err
			}
			// Instagram only showed a short message, such as that the password is wrong. Its form is still there.
			l.teller.Log("Instagram answered the password with a short message")
			l.carried = strings.TrimSuffix(toast.Error(), ".")
			input = map[string]string{}
			step, err = l.do(ctx, input)
			continue
		}
		if step == nil {
			return l.finish()
		}
		question, err2 := l.read(step)
		if err2 != nil {
			problem := l.problem(err2)
			l.teller.Tell(Message{Error: &problem})
			return err2
		}
		if own := l.ownAnswer(question); own != nil && automatic < maxAutomatic {
			automatic++
			input = own
			step, err = l.do(ctx, input)
			continue
		}
		automatic = 0
		if question.Error == "" {
			question.Error = l.carried
		}
		l.carried = ""
		l.teller.Tell(Message{Step: question})
		if start.Password == "" {
			return nil
		}
		if question.Kind == "approve" {
			input = map[string]string{}
			step, err = l.awaitApproval(ctx, question)
			continue
		}
		step, input, err = l.awaitAnswer(ctx, question)
	}
}

func (l *Login) do(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	given := make(map[string]string, len(input)) // The library removes what it has used.
	for name, value := range input {
		given[name] = value
	}
	return l.flow.Do(ctx, given)
}

func (l *Login) finish() error {
	session := l.flow.Session()
	if session == nil || session.Authorization == "" || session.UserID == "" {
		l.teller.Tell(Message{Error: &Problem{Code: "internal", Detail: "Instagram finished the login without giving a session"}})
		return errors.New("no session")
	}
	l.teller.Tell(Message{Session: session, App: &app})
	return nil
}

func (l *Login) read(step *bridgev2.LoginStep) (*Question, error) {
	name := strings.TrimPrefix(strings.TrimPrefix(step.StepID, stepPrefix), "caa.")
	question := &Question{Name: name}
	question.Text, question.Error = words(step.Instructions)
	if name != "code_action" && name != "otp_code" {
		l.resend, l.another = false, false
	}
	switch step.Type {
	case bridgev2.LoginStepTypeDisplayAndWait:
		question.Kind = "approve"
		question.Another = step.DisplayAndWaitParams != nil && step.DisplayAndWaitParams.CanCancel
		return question, nil
	case bridgev2.LoginStepTypeUserInput:
	default:
		if name == "recaptcha" {
			return nil, bridgev2.RespError{ErrCode: errorPrefix + "GOOGLE_RECAPTCHA"}
		}
		return nil, fmt.Errorf("unexpected new screen %s", name)
	}
	params := step.UserInputParams
	if params == nil || len(params.Fields) == 0 {
		return nil, fmt.Errorf("unexpected new screen %s", name)
	}
	field := params.Fields[0]
	question.field, question.Another = field.ID, params.CanCancel
	for _, option := range field.Options {
		question.Options = append(question.Options, option.Value)
	}
	switch {
	case name == "email_password" || name == "password":
		question.Kind, question.Options = "credentials", nil
	case name == "code_action":
		question.Kind, question.field = "code", "otp_code"
		l.resend, l.another = slices.Contains(question.Options, newCode), slices.Contains(question.Options, anotherWay)
		question.Resend, question.Another, question.Options = l.resend, l.another, nil
	case name == "otp_code" && (l.resend || l.another):
		question.Kind, question.Resend, question.Another = "code", l.resend, l.another
	case name == "captcha":
		question.Kind = "puzzle"
		for _, attachment := range params.Attachments {
			if strings.HasPrefix(attachment.Info.MimeType, "image/") {
				question.Image = "data:" + attachment.Info.MimeType + ";base64," + base64.StdEncoding.EncodeToString(attachment.Content)
			}
		}
		if question.Image == "" {
			return nil, errors.New("the captcha has no image")
		}
	case field.Type == bridgev2.LoginInputFieldTypeSelect:
		question.Kind = "choose"
	default:
		question.Kind = "code"
	}
	return question, nil
}

// ownAnswer is for what doesn't need the user: closing a message, and picking the account whose name they typed.
func (l *Login) ownAnswer(question *Question) map[string]string {
	if question.Kind != "choose" {
		return nil
	}
	switch question.Name {
	case "dialog":
		closing := ""
		for _, option := range question.Options {
			if dismiss.MatchString(option) {
				if closing == "" {
					closing = option
				}
			} else if !recovery.MatchString(option) {
				return nil
			}
		}
		if closing != "" {
			l.carried = strings.Join(strings.Fields(question.Text), " ")
			return map[string]string{question.field: closing}
		}
	case "account_manager", "account_selection":
		for _, option := range question.Options {
			if strings.EqualFold(option, strings.TrimPrefix(l.username, "@")) {
				return map[string]string{question.field: option}
			}
		}
	}
	return nil
}

func (l *Login) awaitAnswer(ctx context.Context, question *Question) (step *bridgev2.LoginStep, input map[string]string, err error) {
	for {
		var answer Answer
		var listen <-chan time.Time
		if pause := l.flow.Listening(); pause > 0 {
			listen = time.After(pause)
		}
		select {
		case answer = <-l.answers:
		case <-listen:
			if l.flow.Listen(ctx) {
				l.teller.Log("The login was approved while another question was shown")
				input = map[string]string{}
				step, err = l.do(ctx, input)
				return step, input, err
			}
			continue
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
		input = map[string]string{}
		switch {
		case question.Kind == "credentials" && answer.Password != "":
			l.teller.Hide(answer.Username, answer.Password)
			input["password"] = answer.Password
			if question.Name != "password" || !strings.EqualFold(answer.Username, l.username) {
				if question.Name == "password" {
					l.flow.Restart() // Instagram only asks for the password again, but they want another account.
				}
				l.username, input["username"] = answer.Username, answer.Username
			}
		case (question.Kind == "code" || question.Kind == "puzzle") && answer.Code != "":
			l.teller.Hide(answer.Code)
			input[question.field] = answer.Code
			if question.Name == "code_action" {
				input["code_action"] = enterCode
			}
		case question.Kind == "choose" && slices.Contains(question.Options, answer.Choice):
			input[question.field] = answer.Choice
		case answer.Action == "resend" && question.Resend, answer.Action == "another" && question.Another:
			if question.Name != "code_action" {
				if err = l.flow.Back(ctx); err != nil {
					return nil, input, err
				}
			}
			if l.resend || l.another {
				input["code_action"] = map[string]string{"resend": newCode, "another": anotherWay}[answer.Action]
			}
		default:
			continue // For a question that is no longer there.
		}
		step, err = l.do(ctx, input)
		return step, input, err
	}
}

// awaitApproval asks Instagram until the login is approved, unless the user wants another way.
func (l *Login) awaitApproval(ctx context.Context, question *Question) (*bridgev2.LoginStep, error) {
	type result struct {
		step *bridgev2.LoginStep
		err  error
	}
	waiting, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	done := make(chan result, 1)
	ask := func() {
		defer func() {
			if problem := recover(); problem != nil {
				done <- result{err: fmt.Errorf("%v", problem)}
			}
		}()
		step, err := l.do(waiting, nil)
		done <- result{step, err}
	}
	go ask()
	started, lost := time.Now(), 0
	for {
		select {
		case answer := <-l.answers:
			if answer.Action == "another" && question.Another {
				stop(bridgev2.ErrLoginStepCancelled)
			}
		case got := <-done:
			switch {
			case got.err == nil:
				l.teller.Log(fmt.Sprintf("The wait for the approval ended after %d seconds", int(time.Since(started).Seconds())))
				return got.step, nil
			case errors.Is(context.Cause(waiting), bridgev2.ErrLoginStepCancelled) && ctx.Err() == nil:
				if err := l.flow.Back(ctx); err != nil {
					return nil, err
				}
				return l.do(ctx, nil)
			case (errors.Is(got.err, httpclient.ErrRequestFailed) || errors.Is(got.err, httpclient.ErrResponseReadFailed)) && lost < maxLostPolls && ctx.Err() == nil:
				lost++
				l.teller.Log("The connection failed while waiting for the approval, so it asks again")
				go ask()
			default:
				return nil, got.err
			}
		}
	}
}

// words separates what Instagram says from what was wrong. Texts of the library itself are left out: the caller has its own.
func words(message l10n.Message) (text, problem string) {
	if message.IsLocalizable() {
		switch value := message.Params["error"].(type) {
		case l10n.Message:
			problem = value.Text
		case string:
			problem = value
		}
	} else {
		text = strings.TrimSpace(message.Text)
		for _, known := range knownErrors {
			if rest, found := strings.CutPrefix(text, known+"."); found {
				text, problem = strings.TrimSpace(rest), known
				break
			}
		}
	}
	if problem == codeIsComing { // Good news.
		text, problem = codeIsComing+".", ""
	}
	return text, problem
}

const errorPrefix = "FI.MAU.META_"

var errorCodes = map[string]string{
	"AFAD_STOPPED": "not_approved", "GOOGLE_RECAPTCHA": "puzzle", "PASSKEY_MANDATORY": "passkey", "OAUTH_MANDATORY": "google",
	"NO_SUPPORTED_MFA": "no_way", "NO_SMS_AVAILABLE": "no_sms", "RATE_LIMITED": "limited", "ACCOUNT_SUSPENDED": "locked",
	"ACCOUNT_RECOVERY_REQUIRED": "check_app", "PASSWORD_RESET_REQUIRED": "reset_password", "UNINFORMATIVE_ERROR": "no_reason",
	"CHALLENGE_ERROR": "check_app", "CHECKPOINT_ERROR": "check_app", "CONSENT_ERROR": "check_app", "PHONE_NUMBER": "no_reason", "MATRIX_ID": "no_reason",
}

func describe(err error) string {
	var known bridgev2.RespError
	var checkpoint bloks.CheckpointError
	switch {
	case errors.Is(err, httpclient.ErrRateLimited), bloks.IsRateLimitError(err):
		return "limited"
	case errors.Is(err, httpclient.ErrAccountSuspended):
		return "locked"
	case errors.Is(err, httpclient.ErrChallengeRequired), errors.Is(err, httpclient.ErrCheckpointRequired), errors.Is(err, httpclient.ErrConsentRequired):
		return "check_app"
	case errors.As(err, &known):
		if code := errorCodes[strings.TrimPrefix(known.ErrCode, errorPrefix)]; code != "" {
			return code
		}
	case errors.Is(err, instameow.ErrInstagramAccountManagerTwoFactorRequired), errors.Is(err, instameow.ErrInstagramAccountManagerSwitchFailed):
		return "other_account"
	case bloks.IsUnsupportedFlowError(err):
		return "unknown_screen"
	case errors.As(err, &checkpoint):
		return "refused"
	case errors.Is(err, httpclient.ErrRequestFailed), errors.Is(err, httpclient.ErrResponseReadFailed):
		return "unreachable"
	}
	return "unknown"
}

func (l *Login) problem(err error) Problem {
	found := Problem{Code: describe(err), Detail: l.teller.Clean(err.Error())}
	var checkpoint bloks.CheckpointError
	if errors.As(err, &checkpoint) {
		found.Text = strings.Trim(checkpoint.Error(), ": ") // What Instagram would show in its app.
	}
	return found
}
