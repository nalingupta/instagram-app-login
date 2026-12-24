package main

import (
	"reflect"
	"unsafe"
)

// setEmbedded fills the unexported error inside one of the library's error types.
func setEmbedded(target any, err error) {
	field := reflect.ValueOf(target).Elem().Field(0)
	reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.ValueOf(&err).Elem())
}
