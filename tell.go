package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"go.mau.fi/mautrix-meta/pkg/messagix/types"
)

// Message is one line of output. Only one of the fields is set, except that App comes with Session.
type Message struct {
	Log     string                        `json:"log,omitempty"` // Safe to keep: never what was typed, and no addresses, codes or keys.
	Phone   *Phone                        `json:"phone,omitempty"`
	Step    *Question                     `json:"step,omitempty"`
	Session *types.InstagramNativeSession `json:"session,omitempty"`
	App     *App                          `json:"app,omitempty"`
	Error   *Problem                      `json:"error,omitempty"`
}

// Problem is why the login ended. Text is Instagram's, for the user. Detail is for the log.
type Problem struct {
	Code   string `json:"code"`
	Text   string `json:"text,omitempty"`
	Detail string `json:"detail,omitempty"`
}

type Teller struct {
	lock    sync.Mutex
	out     *json.Encoder
	secrets []string
	last    string
}

func (t *Teller) Tell(message Message) {
	t.lock.Lock()
	defer t.lock.Unlock()
	_ = t.out.Encode(message)
}

// Log leaves out what was just said, because waiting for an approval repeats the same request.
func (t *Teller) Log(line string) {
	t.lock.Lock()
	repeated := line == t.last
	t.last = line
	t.lock.Unlock()
	if !repeated {
		t.Tell(Message{Log: line})
	}
}

// Hide keeps what the user typed out of everything that is logged.
func (t *Teller) Hide(typed ...string) {
	t.lock.Lock()
	defer t.lock.Unlock()
	t.secrets = append(t.secrets, typed...)
}

var private = regexp.MustCompile(`(?i)\w+://\S+` + // Addresses.
	`|\S*@\S*|\S*[*•]\S*` + // Contacts, also half hidden ones.
	`|\+?\d[\d ()-]{3,}\d|\d{4,}` + // Phone numbers, codes and IDs.
	`|[A-Za-z0-9+/_=-]{28,}`) // Keys.

const maxDetail = 300

// Clean makes a text safe to log.
func (t *Teller) Clean(text string) string {
	t.lock.Lock()
	defer t.lock.Unlock()
	for _, secret := range t.secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "…")
		}
	}
	// Instagram's names for its screens are long, but are words of small letters.
	text = private.ReplaceAllStringFunc(text, func(found string) string {
		if screenName.MatchString(found) {
			return found
		}
		return "…"
	})
	text = strings.Join(strings.Fields(text), " ")
	if runes := []rune(text); len(runes) > maxDetail {
		text = string(runes[:maxDetail]) + "…"
	}
	return text
}

var screenName = regexp.MustCompile(`^[a-z]+([_-][a-z]+)+$`)

// What the library notes, and which of its details are safe. Everything else stays out.
var noted = map[string][]string{
	"Transitioned login step":                                                            {"old_state", "new_state"},
	"Requested user input":                                                               {"cur_state", "step_id"},
	"Got intra-screen error, remaining in current state":                                 {"cur_state"},
	"Redirected explicitly back to same page":                                            nil,
	"Displaying new screen from Bloks":                                                   {"screen"},
	"Displaying native Bloks dialog":                                                     {"state", "dialog_title", "button_count"},
	"Invoking RPC from Bloks":                                                            {"rpc"},
	"Classified two-step verification entrypoint":                                        {"entrypoint_state", "supported_method_count", "unsupported_method_count"},
	"Got error from username/password submission":                                        {"error_kind", "bloks_identifier"},
	"Can't find reCAPTCHA webview":                                                       nil,
	"Meta couldn't send an SMS code":                                                     nil,
	"Instagram refused to resend the code":                                               nil,
	"Instagram resend code request did not complete":                                     nil,
	"Instagram requested the logged-in reset password screen":                            {"login_already_handled"},
	"Failed to register Instagram USDID":                                                 nil,
	"Failed to load Instagram Account Manager profiles, continuing with current account": nil,
	"Request rate limited, retrying with new proxy":                                      nil,
	"Request failed, retrying":                                                           {"error"},
	"Request failed, giving up":                                                          {"error"},
	"Request failed, cannot be retried":                                                  {"error"},
}

// Journal is where the library writes its log.
type Journal struct{ teller *Teller }

func (j *Journal) Write(line []byte) (int, error) {
	var event map[string]any
	if json.Unmarshal(line, &event) != nil {
		return len(line), nil
	}
	message, _ := event["message"].(string)
	details, known := noted[message]
	if !known {
		return len(line), nil
	}
	for _, name := range details {
		if value, given := event[name]; given && value != "" {
			message += fmt.Sprintf(" | %s: %s", name, j.teller.Clean(fmt.Sprint(value)))
		}
	}
	j.teller.Log(message)
	return len(line), nil
}
