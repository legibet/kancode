package rpc

import (
	"bytes"
	"context"
	"encoding/gob"
	"errors"
	"io"
	"io/fs"
	"reflect"
	"sync"
)

// Errors cross the connection as their message and what they are, among
// the errors both ends know: the sentinels they match (errors.Is) and
// the typed errors found in them (errors.As). What code does with a
// host's error, it does the same with a remote host's.

var known struct {
	sync.RWMutex
	sentinels map[string]error
	types     map[string]reflect.Type // of the struct a *T error points to
}

func init() {
	known.sentinels = map[string]error{}
	known.types = map[string]reflect.Type{}
	RegisterError("context.Canceled", context.Canceled)
	RegisterError("context.DeadlineExceeded", context.DeadlineExceeded)
	RegisterError("fs.ErrNotExist", fs.ErrNotExist)
	RegisterError("fs.ErrExist", fs.ErrExist)
	RegisterError("fs.ErrPermission", fs.ErrPermission)
	RegisterError("io.EOF", io.EOF)
}

// RegisterError has an error that matches sentinel at one end match it
// at the other, by name, which both ends register alike.
func RegisterError(name string, sentinel error) {
	known.Lock()
	defer known.Unlock()
	known.sentinels[name] = sentinel
}

// RegisterErrorType has an error holding a *T at one end hold one with
// the same exported fields at the other, by name. *T is the error type,
// of fields gob can send.
func RegisterErrorType[T any](name string) {
	if !reflect.TypeFor[*T]().Implements(reflect.TypeFor[error]()) {
		panic("rpc: *" + reflect.TypeFor[T]().String() + " is no error")
	}
	known.Lock()
	defer known.Unlock()
	known.types[name] = reflect.TypeFor[T]()
}

// wireError is an error as sent.
type wireError struct {
	Msg   string
	Is    []string          // sentinels it matches
	Typed map[string][]byte // typed errors in it, as gob
}

func encodeError(err error) *wireError {
	we := &wireError{Msg: err.Error()}
	known.RLock()
	defer known.RUnlock()
	for name, sentinel := range known.sentinels {
		if errors.Is(err, sentinel) {
			we.Is = append(we.Is, name)
		}
	}
	for name, t := range known.types {
		target := reflect.New(reflect.PointerTo(t)) // a **T for errors.As
		if !errors.As(err, target.Interface()) {
			continue
		}
		var b bytes.Buffer
		if gob.NewEncoder(&b).EncodeValue(target.Elem().Elem()) == nil {
			if we.Typed == nil {
				we.Typed = map[string][]byte{}
			}
			we.Typed[name] = b.Bytes()
		}
	}
	return we
}

func (we *wireError) decode() error {
	e := &remoteError{msg: we.Msg}
	known.RLock()
	defer known.RUnlock()
	for _, name := range we.Is {
		if sentinel, ok := known.sentinels[name]; ok {
			e.is = append(e.is, sentinel)
		}
	}
	for name, data := range we.Typed {
		t, ok := known.types[name]
		if !ok {
			continue
		}
		v := reflect.New(t)
		if gob.NewDecoder(bytes.NewReader(data)).DecodeValue(v.Elem()) == nil {
			e.is = append(e.is, v.Interface().(error))
		}
	}
	return e
}

// remoteError is an error a method returned at the other end.
type remoteError struct {
	msg string
	is  []error
}

func (e *remoteError) Error() string   { return e.msg }
func (e *remoteError) Unwrap() []error { return e.is }
