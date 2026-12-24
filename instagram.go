package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-meta/pkg/instameow"
	"go.mau.fi/mautrix-meta/pkg/messagix/bloks"
	"go.mau.fi/mautrix-meta/pkg/messagix/cookies"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"
	"go.mau.fi/mautrix-meta/pkg/messagix/useragent"
	"go.mau.fi/util/exhttp"
	"maunium.net/go/mautrix/bridgev2"
)

// Phone is what Instagram recognises this installation of its app by. Kept, it asks for less at the next login.
type Phone struct {
	Device *types.InstagramLoginDevice                  `json:"device,omitempty"`
	Nonces map[string]types.InstagramVettedDeviceNonces `json:"nonces,omitempty"`
}

// App says how later requests with the session must describe themselves, so that they look like the app that logged in.
type App struct {
	UserAgent    string `json:"user_agent"`
	Bloks        string `json:"bloks_versioning_id"`
	Capabilities string `json:"capabilities"`
}

var app = App{useragent.IGAndroidUserAgent, bloks.BloksVersionInstagramAndroid, useragent.IGAndroidCapabilities}

// Instagram is the real one.
type Instagram struct {
	client   *instameow.Client
	teller   *Teller
	approval *Approval
}

func NewInstagram(proxy string, phone Phone, teller *Teller) (*Instagram, error) {
	settings := exhttp.SensibleClientSettings
	if proxy != "" {
		address, err := url.Parse(proxy)
		if err != nil || address.Host == "" {
			return nil, errors.New("bad proxy") // Without the details, which can include its password.
		}
		settings.HTTPProxy = func(*http.Request) (*url.URL, error) { return address, nil }
	}
	if phone.Nonces == nil {
		phone.Nonces = map[string]types.InstagramVettedDeviceNonces{}
	}
	jar := &cookies.Cookies{Platform: types.Instagram}
	jar.UpdateValues(nil)
	save := func() error {
		teller.Tell(Message{Phone: &phone})
		return nil
	}
	nonces := make(map[string]types.InstagramVettedDeviceNonces, len(phone.Nonces)) // The library changes its own copy.
	for user, nonce := range phone.Nonces {
		nonces[user] = nonce
	}
	client := instameow.NewClient(instameow.ClientParams{
		Cookies:            jar,
		Log:                zerolog.New(&Journal{teller: teller}).Level(zerolog.DebugLevel),
		Settings:           settings,
		MobileLoginDevice:  phone.Device,
		VettedDeviceNonces: nonces,
		SaveMobileLoginDevice: func(_ context.Context, device types.InstagramLoginDevice) error {
			phone.Device = &device
			return save()
		},
		SaveVettedDeviceNonces: func(_ context.Context, user string, nonce types.InstagramVettedDeviceNonces) error {
			phone.Nonces[user] = nonce
			return save()
		},
		DeleteVettedDeviceNonces: func(_ context.Context, user string) error {
			delete(phone.Nonces, user)
			return save()
		},
	})
	return &Instagram{client: client, teller: teller}, nil
}

func (i *Instagram) Do(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	if input == nil {
		input = map[string]string{}
	}
	if i.approval == nil && input["password"] != "" {
		// Without the password this only opens the login, which happens first anyway.
		if step, err := i.client.DoInstagramCAALoginSteps(ctx, map[string]string{"username": input["username"]}); err != nil {
			return step, err
		}
		if browser := browserOf(i.client); browser != nil {
			i.approval = watch(browser, i.teller)
		} else {
			i.teller.Log("The library's screens can't be watched")
		}
	}
	step, err := i.client.DoInstagramCAALoginSteps(ctx, input)
	if i.approval != nil && i.approval.recover(err) {
		return i.client.DoInstagramCAALoginSteps(ctx, map[string]string{})
	}
	return step, err
}

func (i *Instagram) Back(ctx context.Context) error {
	back := func() error { return i.client.CancelInstagramCAALoginStep(ctx) }
	if i.approval == nil {
		return back()
	}
	return i.approval.leave(back)
}

func (i *Instagram) Listening() time.Duration {
	if i.approval == nil || i.approval.poll == nil {
		return 0
	}
	return i.approval.interval
}

func (i *Instagram) Listen(ctx context.Context) bool { return i.approval.listen(ctx) }

func (i *Instagram) Restart() {
	i.client.ClearInstagramCAALoginState()
	i.approval = nil
}

func (i *Instagram) Session() *types.InstagramNativeSession {
	return i.client.GetInstagramNativeSession()
}
