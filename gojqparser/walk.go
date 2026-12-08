package gojqparser

import "reflect"

// Walk visits all nodes of type *T in the AST.
func Walk[T any](v any, fn func(*T)) {
	walk(reflect.ValueOf(v), fn)
}

func walk[T any](v reflect.Value, fn func(*T)) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return
		}
		if v.CanInterface() {
			if t, ok := v.Interface().(*T); ok {
				fn(t)
				return
			}
		}
		walk(v.Elem(), fn)
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			walk(v.Index(i), fn)
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			walk(v.Field(i), fn)
		}
	}
}
