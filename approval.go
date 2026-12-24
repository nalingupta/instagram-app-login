package main

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unsafe"

	"go.mau.fi/mautrix-meta/pkg/instameow"
	"go.mau.fi/mautrix-meta/pkg/messagix/bloks"
)

const (
	approvalScreen = "two_step_verification.approve_from_another_device"
	approvalPoll   = "two_step_verification.has_been_allowed.async"
	deniedScreen   = "approve_from_another_device.xmds.challenged_device_denied"

	minListen   = 3 * time.Second // Between requests while the user looks at another screen.
	reportEvery = time.Minute     // How often an answer that stays the same is logged.
)

// Approval follows Instagram's request to approve the login on another device.
//
// The library leaves that screen for the list of other ways as soon as it opens, and opens it a second time if the user picks it
// there. Then it may keep asking about the first request, because it keeps the first screen's shared values. Instagram's own app
// stays on the first screen, and goes on asking while the user looks at the other ways. So does this.
type Approval struct {
	browser *bloks.Browser
	teller  *Teller

	stayed   bool                        // On the first screen, where the library would have left.
	poll     func(context.Context) error // Asks about a request whose screen the user has left.
	interval time.Duration

	asked    int
	last     string
	reported time.Time
}

// watch must be called before the password is sent, because every screen gets its own copy of the bridge.
func watch(browser *bloks.Browser, teller *Teller) *Approval {
	a := &Approval{browser: browser, teller: teller}
	bridge := browser.Bridge
	show, act, cancel := bridge.DisplayNewScreen, bridge.DoActionRPC, bridge.CancelTimer
	bridge.DisplayNewScreen = func(ctx context.Context, name, tag string, page *bloks.BloksBundle) error {
		approval := strings.HasSuffix(name, approvalScreen)
		if approval {
			a.poll = nil
			a.describe(page)
		}
		err := show(ctx, name, tag, page)
		if err == nil && approval && browser.State == bloks.StateMFALandingPage {
			browser.State, a.stayed = bloks.StateAFADPage, true
			browser.MFACanGoBack = page.FindDescendant(bloks.FilterByAttribute("bk.data.TextSpan", "text", anotherWay)).FindContainingButton() != nil
		}
		return err
	}
	bridge.DoActionRPC = func(ctx context.Context, name string, params map[string]string) (*bloks.BloksScriptNode, error) {
		action, err := act(ctx, name, params)
		if strings.HasSuffix(name, approvalPoll) {
			a.note(params, action, err)
		}
		return action, err
	}
	bridge.CancelTimer = func(name string) error {
		if name == "approve_from_another_device_polling_timer" {
			a.poll = nil
		}
		return cancel(name)
	}
	return a
}

// recover goes on the library's way if the first screen can't be waited on.
func (a *Approval) recover(err error) bool {
	if err == nil || !a.stayed || a.browser.State != bloks.StateAFADPage {
		return false
	}
	a.stayed = false
	a.teller.Log("The first approval screen can't be waited on: " + a.teller.Clean(err.Error()))
	a.browser.State = bloks.StateMFALandingPage
	return true
}

// leave keeps asking about the request after the user went to the other ways, unless Instagram's screen stops that itself.
func (a *Approval) leave(back func() error) error {
	if a.browser.State != bloks.StateAFADPageWaiting {
		return back()
	}
	a.poll, a.interval = a.browser.AFADCallback, max(a.browser.AFADInterval, minListen)
	err := back()
	if err != nil {
		a.poll = nil
	}
	return err
}

// listen asks once. It reports whether the login has moved on.
func (a *Approval) listen(ctx context.Context) bool {
	before := a.browser.PageTransitionCount
	if err := a.poll(ctx); err != nil {
		a.poll = nil
		if ctx.Err() == nil {
			a.teller.Log("It no longer asks about the approval: " + a.teller.Clean(err.Error()))
		}
	}
	return a.browser.State == bloks.StateSuccess || a.browser.PageTransitionCount != before
}

var shownNumber = regexp.MustCompile(`^\d{1,3}$`)

// describe logs what matters about the screen, without its texts.
func (a *Approval) describe(page *bloks.BloksBundle) {
	number := page.FindDescendant(func(comp *bloks.BloksTreeComponent) bool {
		return comp.ComponentID == "bk.data.TextSpan" && shownNumber.MatchString(strings.TrimSpace(comp.GetAttribute("text")))
	}) != nil
	var stale []string
	if current := a.browser.CurrentPage.GetInterpreter(); current != nil {
		for _, item := range page.Layout.Payload.Variables {
			kept := current.GlobalVars[item.ID]
			if item.Type == "gs" && item.Info.InitialScript == nil && kept != nil && !reflect.DeepEqual(kept.Flatten(false), bloks.BloksLiteralFromJavaScript(item.Info.Initial).Flatten(false)) {
				stale = append(stale, string(item.ID))
			}
		}
	}
	a.teller.Log(fmt.Sprintf("Instagram opens an approval screen | shows a number: %t | shared values kept from before: %s", number, a.names(stale)))
}

// note logs what Instagram answers about the approval, by the names of what its answer runs. Values stay out.
func (a *Approval) note(params map[string]string, action *bloks.BloksScriptNode, err error) {
	a.asked++
	if a.asked == 1 {
		var sent map[string]any
		_ = json.Unmarshal([]byte(params["params"]), &sent)
		given, empty := split("", sent)
		a.teller.Log(fmt.Sprintf("It asks about the approval with: %s | empty: %s", a.names(given), a.names(empty)))
	}
	answer := "no answer"
	if err == nil {
		answer = a.read(action)
	}
	if answer == a.last && time.Since(a.reported) < reportEvery {
		return
	}
	a.last, a.reported = answer, time.Now()
	a.teller.Log(fmt.Sprintf("Instagram's answer %d about the approval: %s", a.asked, answer))
}

func (a *Approval) read(action *bloks.BloksScriptNode) string {
	var runs []string
	meaning := "waiting"
	walk(action, func(name string) {
		switch {
		case strings.Contains(name, "HandleLoginResponse"):
			meaning = "approved"
		case strings.Contains(name, deniedScreen):
			meaning = "denied"
		}
		if !slices.Contains(runs, name) {
			runs = append(runs, name)
		}
	})
	return meaning + " | runs: " + a.names(runs)
}

const maxNames = 40

func (a *Approval) names(names []string) string {
	if len(names) == 0 {
		return "nothing"
	}
	more := ""
	if len(names) > maxNames {
		names, more = names[:maxNames], ", …"
	}
	clean := make([]string, len(names))
	for idx, name := range names {
		clean[idx] = "…"
		if plainName.MatchString(name) {
			clean[idx] = name
		}
	}
	return strings.Join(clean, ", ") + more
}

// Names of Instagram's functions, screens and fields: words, not keys or numbers.
var plainName = regexp.MustCompile(`^[A-Za-z]{1,24}\d{0,2}([._:][A-Za-z]{1,24}\d{0,2})*$`)

// walk visits the names of all functions, and of the screens they are about.
func walk(node *bloks.BloksScriptNode, visit func(string)) {
	if node == nil {
		return
	}
	switch content := node.Content.(type) {
	case *bloks.BloksScriptFuncall:
		visit(string(content.Function))
		for idx := range content.Args {
			walk(&content.Args[idx], visit)
		}
	case *bloks.BloksScriptLiteral:
		if text, ok := content.Value().(string); ok && strings.HasPrefix(text, "com.bloks.") {
			visit(text)
		}
	}
}

// split lists the names of the fields that have a value, and of those that don't.
func split(prefix string, fields map[string]any) (given, empty []string) {
	for name, value := range fields {
		switch value := value.(type) {
		case map[string]any:
			g, e := split(prefix+name+".", value)
			given, empty = append(given, g...), append(empty, e...)
		case nil:
			empty = append(empty, prefix+name)
		default:
			if value == "" {
				empty = append(empty, prefix+name)
			} else {
				given = append(given, prefix+name)
			}
		}
	}
	slices.Sort(given)
	slices.Sort(empty)
	return given, empty
}

// browserOf gets at the library's screens, which it keeps to itself. nil if there are none yet, or if a new version keeps them elsewhere.
func browserOf(client *instameow.Client) *bloks.Browser {
	login := reflect.ValueOf(client).Elem().FieldByName("caaLogin")
	if !login.IsValid() || login.Kind() != reflect.Pointer || login.IsNil() {
		return nil
	}
	field := login.Elem().FieldByName("Browser")
	if !field.IsValid() || field.Type() != reflect.TypeFor[*bloks.Browser]() {
		return nil
	}
	return *(**bloks.Browser)(unsafe.Pointer(field.UnsafeAddr()))
}
