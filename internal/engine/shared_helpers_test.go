package engine

import (
	"reflect"
	"testing"
)

func TestNULSeparatedNames(t *testing.T) {
	got := nulSeparatedNames([]byte("one\x00two\x00"))
	if want := []string{"one", "two", ""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("nulSeparatedNames() = %#v, want %#v", got, want)
	}
}
