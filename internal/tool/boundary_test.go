package tool_test

import (
	"reflect"
	"testing"

	"github.com/ckyong826/gocode/internal/tool"
)

func TestRegistryDoesNotExposeImplementations(t *testing.T) {
	typ := reflect.TypeOf((*tool.Registry)(nil))
	for i := 0; i < typ.NumMethod(); i++ {
		if name := typ.Method(i).Name; name != "Definitions" {
			t.Errorf("unexpected public registry method: %s", name)
		}
	}
}
