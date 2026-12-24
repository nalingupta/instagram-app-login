package main

import (
	"reflect"
	"testing"
	"unsafe"

	"go.mau.fi/mautrix-meta/pkg/instameow"
	"go.mau.fi/mautrix-meta/pkg/messagix/bloks"
)

// setEmbedded fills the unexported error inside one of the library's error types.
func setEmbedded(target any, err error) {
	field := reflect.ValueOf(target).Elem().Field(0)
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.ValueOf(&err).Elem())
}

// putBrowser gives the library's client a login with these screens.
func putBrowser(t *testing.T, client *instameow.Client, browser *bloks.Browser) {
	field := reflect.ValueOf(client).Elem().FieldByName("caaLogin")
	if !field.IsValid() {
		t.Fatal("the library's client has no caaLogin")
	}
	login := reflect.New(field.Type().Elem())
	login.Elem().FieldByName("Browser").Set(reflect.ValueOf(browser))
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(login)
}
