package wopi

import (
	"testing"
	"time"
)

func TestCredentialOperationFileAndExpiryBinding(t *testing.T) {
	s := &Service{secret: [32]byte{1, 2, 3}}
	c := claims{File: "file-a", Base: "version-a", Launch: "launch-a", Write: true, Expires: time.Now().Add(time.Minute).UnixMilli()}
	launch := s.sign(c)
	if _, ok := s.verify(launch, c.File, false); !ok {
		t.Fatal("launch credential refused")
	}
	if _, ok := s.verify(launch, c.File, true); ok {
		t.Fatal("browser launch credential admitted to a WOPI callback")
	}
	c.Callback = true
	callback := s.sign(c)
	for _, probe := range []struct {
		token, file string
		callback    bool
	}{
		{callback, c.File, false},
		{callback, "file-b", true},
		{callback + "tampered", c.File, true},
	} {
		if _, ok := s.verify(probe.token, probe.file, probe.callback); ok {
			t.Fatal("credential escaped its binding")
		}
	}
	c.Expires = time.Now().UnixMilli()
	if _, ok := s.verify(s.sign(c), c.File, true); ok {
		t.Fatal("expired callback credential admitted")
	}
}
