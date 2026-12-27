package service

import (
	"bytes"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFramesRoundTripForEachKind(t *testing.T) {
	for _, kind := range []byte{FrameAlive, FrameOutput, FrameLog, FrameStatus, FrameError, FrameInput} {
		for _, payload := range []string{"", "x", strings.Repeat("y", MaxFrame)} {
			var b bytes.Buffer
			if err := WriteFrame(&b, kind, []byte(payload)); err != nil {
				t.Fatal(err)
			}
			if b.Len() != 5+len(payload) || b.Bytes()[0] != kind {
				t.Fatalf("kind %d: the frame is %d bytes, starts with %d", kind, b.Len(), b.Bytes()[0])
			}
			k, p, err := ReadFrame(&b)
			if err != nil || k != kind || string(p) != payload {
				t.Fatalf("kind %d: read %d, %d bytes, %v", kind, k, len(p), err)
			}
			if _, _, err := ReadFrame(&b); err != io.EOF {
				t.Fatalf("after the last frame: %v, want EOF", err)
			}
		}
	}
}

func TestTheLengthIsFourBytesHighByteFirst(t *testing.T) {
	var b bytes.Buffer
	WriteFrame(&b, FrameOutput, make([]byte, 0x0102))
	if got := b.Bytes()[:5]; !bytes.Equal(got, []byte{1, 0, 0, 1, 2}) {
		t.Fatalf("header %v", got)
	}
}

func TestWriteFrameRefusesAPayloadAboveTheBound(t *testing.T) {
	if err := WriteFrame(io.Discard, FrameOutput, make([]byte, MaxFrame+1)); err == nil {
		t.Fatal("a payload above 1 MiB was written")
	}
}

func TestReadFrameReportsACutAndALengthAboveTheBound(t *testing.T) {
	for name, c := range map[string]struct {
		in   []byte
		want error
	}{
		"short header":  {[]byte{1, 0, 0}, io.ErrUnexpectedEOF},
		"short payload": {[]byte{1, 0, 0, 0, 3, 'a'}, io.ErrUnexpectedEOF},
		"no payload":    {[]byte{1, 0, 0, 0, 3}, io.ErrUnexpectedEOF},
	} {
		if _, _, err := ReadFrame(bytes.NewReader(c.in)); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	_, _, err := ReadFrame(bytes.NewReader([]byte{1, 0, 0x10, 0, 1}))
	if err == nil || errors.Is(err, io.ErrUnexpectedEOF) || err == io.EOF {
		t.Errorf("a length above 1 MiB: %v, want an error that is no cut", err)
	}
}

func TestAnErrorFrameHoldsWhatWriteErrorWrites(t *testing.T) {
	for _, err := range []error{
		Errorf(NotFound, "no such task"),
		errors.New("secret detail"),
		Errorf(InvalidArgument, "%s", strings.Repeat("é", maxMessage)),
	} {
		w := httptest.NewRecorder()
		WriteError(w, err)
		var b bytes.Buffer
		if e := WriteErrorFrame(&b, err); e != nil {
			t.Fatal(e)
		}
		k, p, e := ReadFrame(&b)
		if e != nil || k != FrameError {
			t.Fatalf("read %d, %v", k, e)
		}
		if want := strings.TrimSuffix(w.Body.String(), "\n"); string(p) != want {
			t.Errorf("frame %q, WriteError %q", p, want)
		}
	}
}
