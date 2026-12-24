package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"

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
type Instagram struct{ client *instameow.Client }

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
	return &Instagram{client}, nil
}

func (i *Instagram) Do(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	if input == nil {
		input = map[string]string{}
	}
	return i.client.DoInstagramCAALoginSteps(ctx, input)
}

func (i *Instagram) Back(ctx context.Context) error { return i.client.CancelInstagramCAALoginStep(ctx) }

func (i *Instagram) Restart() { i.client.ClearInstagramCAALoginState() }

func (i *Instagram) Session() *types.InstagramNativeSession {
	return i.client.GetInstagramNativeSession()
}
