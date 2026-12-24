package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"go.mau.fi/mautrix-meta/pkg/messagix/bloks"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"
)

// These run the library's own code for Instagram's screens. Only the screens and the answers are made up.

const (
	fullApproval = "com.bloks.www.ap." + approvalScreen
	picker       = "com.bloks.www.ap.two_step_verification.challenge_picker"
	waiting      = `null`
	approved     = `(bk.action.caa.HandleLoginResponse (bk.action.tree.Make 1 35 "{}"))`
)

func script(t *testing.T, code string) *bloks.BloksTreeScript {
	t.Helper()
	made := &bloks.BloksTreeScript{}
	if _, err := made.AST.ParseAny(code, 0); err != nil {
		t.Fatal(err)
	}
	return made
}

// approvalPage asks about its ticket, which is in a shared value, every millisecond.
func approvalPage(t *testing.T, ticket string, timer bool) *bloks.BloksBundle {
	t.Helper()
	page := &bloks.BloksBundle{}
	if err := json.Unmarshal([]byte(`{"layout":{"bloks_payload":{"data":[],"tree":{"bk.data.TextSpan":{"text":"We sent a notification to your phone."}}}}}`), page); err != nil {
		t.Fatal(err)
	}
	variables := []*bloks.BloksVariable{{ID: "ticket", Type: "gs", Info: bloks.BloksDatumInfo{Name: "ticket", Initial: ticket}}}
	if timer {
		ask := `(bk.action.bloks.AsyncActionWithDataManifestV2 "com.bloks.www.` + approvalPoll + `" (bk.action.map.Make (bk.action.array.Make "params")
 (bk.action.array.Make (bk.action.string.JsonEncode (bk.action.map.Make (bk.action.array.Make "ticket" "nonce")
 (bk.action.array.Make (bk.action.bloks.GetVariable2 "ticket") ""))))) (bk.action.tree.Make 16131 36 (bk.action.core.FuncConst (bk.action.core.GetArg 0))))`
		ask = strings.ReplaceAll(ask, "\n", "")
		variables = append(variables, &bloks.BloksVariable{ID: bloks.BloksVariableID("start" + ticket), Type: "ls", Info: bloks.BloksDatumInfo{InitialScript: script(t,
			`(bk.action.timer.Start null 1 null (bk.action.core.FuncConst `+ask+`) "approve_from_another_device_polling_timer")`)}})
	}
	page.Layout.Payload.Variables = variables
	return page
}

type stage struct {
	browser  *bloks.Browser
	approval *Approval
	tickets  []string
	out      *bytes.Buffer
}

func newStage(t *testing.T, answers ...string) *stage {
	t.Helper()
	s := &stage{out: &bytes.Buffer{}}
	browser, err := bloks.NewBrowser(&bloks.BrowserConfig{Platform: types.Instagram,
		MakeBloksRequest: func(_ context.Context, _ *bloks.BloksDoc, _ string, params bloks.BloksParamsInner, _, _ string) (*bloks.BloksBundle, error) {
			s.tickets = append(s.tickets, fmt.Sprint(params["ticket"]))
			reply := &bloks.BloksBundle{}
			reply.Layout.Payload.Action = script(t, answers[min(len(s.tickets), len(answers))-1])
			return reply, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	s.browser, s.approval = browser, watch(browser, &Teller{out: json.NewEncoder(s.out)})
	browser.CurrentPage, browser.State = &bloks.BloksBundle{}, bloks.StateEmailPasswordPage // The password was just sent.
	if err = browser.CurrentPage.SetupInterpreter(t.Context(), browser.Bridge, nil, true); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *stage) open(t *testing.T, name string, page *bloks.BloksBundle) {
	t.Helper()
	if err := s.browser.CurrentPage.Interpreter.Bridge.DisplayNewScreen(t.Context(), name, "", page); err != nil {
		t.Fatal(err)
	}
}

func TestItStaysOnTheFirstApprovalScreen(t *testing.T) {
	s := newStage(t, waiting, waiting, approved)
	s.open(t, fullApproval, approvalPage(t, "FIRST", true))
	step, err := s.browser.DoLoginStep(t.Context(), map[string]string{})
	if err != nil || step == nil || !strings.HasSuffix(step.StepID, "afad_wait") {
		t.Fatalf("%+v %v", step, err)
	}
	if _, err = s.browser.DoLoginStep(t.Context(), map[string]string{}); err != nil || s.browser.State != bloks.StateSuccess {
		t.Fatal(s.browser.State, err)
	}
	if !slices.Equal(s.tickets, []string{"FIRST", "FIRST", "FIRST"}) {
		t.Fatal(s.tickets)
	}
	logs := s.out.String()
	for _, want := range []string{"with: ticket | empty: nonce", "answer 1 about the approval: waiting", "answer 3 about the approval: approved"} {
		if !strings.Contains(logs, want) {
			t.Errorf("%q isn't in %s", want, logs)
		}
	}
	if strings.Contains(logs, "FIRST") || strings.Contains(logs, "answer 2") {
		t.Error(logs)
	}
}

func TestItListensWhileTheOtherWaysAreShown(t *testing.T) {
	s := newStage(t, waiting, approved)
	s.open(t, fullApproval, approvalPage(t, "FIRST", true))
	if _, err := s.browser.DoLoginStep(t.Context(), map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if err := s.approval.leave(func() error { s.open(t, picker, &bloks.BloksBundle{}); return nil }); err != nil {
		t.Fatal(err)
	}
	if s.approval.interval < minListen || s.approval.listen(t.Context()) || !s.approval.listen(t.Context()) || s.browser.State != bloks.StateSuccess {
		t.Fatal(s.browser.State, s.tickets)
	}
}

func TestASecondApprovalScreenIsNoticed(t *testing.T) {
	s := newStage(t, waiting)
	s.open(t, fullApproval, approvalPage(t, "FIRST", true))
	s.open(t, picker, &bloks.BloksBundle{})
	s.open(t, fullApproval, approvalPage(t, "SECOND", true))
	if s.browser.State != bloks.StateAFADPage || !strings.Contains(s.out.String(), "kept from before: ticket") {
		t.Fatal(s.browser.State, s.out.String())
	}
}

func TestAnApprovalScreenThatCantBeWaitedOnGoesTheLibrarysWay(t *testing.T) {
	s := newStage(t, waiting)
	s.open(t, fullApproval, approvalPage(t, "FIRST", false))
	_, err := s.browser.DoLoginStep(t.Context(), map[string]string{})
	if !s.approval.recover(err) || s.browser.State != bloks.StateMFALandingPage || s.approval.recover(err) {
		t.Fatal(s.browser.State, err)
	}
}

func TestADenialAndOddNamesInTheLog(t *testing.T) {
	a := &Approval{teller: &Teller{}}
	read := func(code string) string { return a.read(&script(t, code).AST) }
	if got := read(`(bk.action.core.If true "com.bloks.www.approve_from_another_device.xmds.challenged_device_denied" "secret text")`); !strings.HasPrefix(got, "denied") || strings.Contains(got, "secret") {
		t.Fatal(got)
	}
	if got := a.names([]string{"server_params.device_id", "eyJkc191c2VyX2lkIjoiNyJ9eyJkc191c2VyX2lkIjoi", "123456", "a b"}); got != "server_params.device_id, …, …, …" {
		t.Fatal(got)
	}
}

func TestTheLibrarysScreensCanBeReached(t *testing.T) {
	flow, err := NewInstagram("http://127.0.0.1:1", Phone{}, &Teller{out: json.NewEncoder(&bytes.Buffer{})})
	if err != nil {
		t.Fatal(err)
	}
	if browserOf(flow.client) != nil {
		t.Fatal("there can't be any yet")
	}
	want := &bloks.Browser{}
	putBrowser(t, flow.client, want)
	if browserOf(flow.client) != want {
		t.Fatal("a new version of the library keeps them elsewhere")
	}
	flow.approval = &Approval{poll: func(context.Context) error { return nil }, interval: time.Second}
	if flow.Listening() != time.Second {
		t.Fatal(flow.Listening())
	}
}
