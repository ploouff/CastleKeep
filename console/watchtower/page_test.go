//go:build !js

package watchtower

import (
	"reflect"
	"testing"
)

// The watchtower's quick look at whether an account or a backup changed
// misses no field.
func TestSameRecords(t *testing.T) {
	check := func(was, now any, same func() bool) {
		v := reflect.ValueOf(now).Elem()
		for i := 0; i < v.NumField(); i++ {
			f := v.Field(i)
			if !v.Type().Field(i).IsExported() {
				continue
			}
			switch f.Kind() {
			case reflect.String:
				f.SetString("x")
			case reflect.Int, reflect.Int64:
				f.SetInt(1)
			case reflect.Slice:
				f.Set(reflect.MakeSlice(f.Type(), 1, 1))
			case reflect.Pointer:
				f.Set(reflect.New(f.Type().Elem()))
			default:
				t.Fatalf("%s: a kind same doesn't know", v.Type().Field(i).Name)
			}
			if same() {
				t.Errorf("%T: a change of %s isn't seen", now, v.Type().Field(i).Name)
			}
			f.SetZero()
			if !same() {
				t.Fatalf("%T: not the same without a change (%s)", now, v.Type().Field(i).Name)
			}
		}
	}
	a, b := &AccountRec{}, &AccountRec{}
	check(a, b, func() bool { return a.same(b) })
	c, d := &BackupRec{}, &BackupRec{}
	check(c, d, func() bool { return c.same(d) })
}
