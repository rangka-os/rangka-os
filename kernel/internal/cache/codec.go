package cache

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"sync"
	"time"
)

// The Valkey cache stores values in a typed JSON form (contract 0136 §2, decision 4): every value is [type, data],
// so a value comes back with the Go types it was stored with (int vs int64 vs float64, a named map type, nil vs an
// empty slice: the API answers [] and null differently). Only registered types are stored: booleans, strings,
// numbers, and the maps (string keys) and slices Register names. Anything else (a struct, a pointer, a function)
// is not cached.

var (
	regMu    sync.RWMutex
	regByT   = map[reflect.Type]string{}
	regByN   = map[string]reflect.Type{}
	timeType = reflect.TypeOf(time.Time{})
)

// Register makes a type storable in the Valkey cache, wherever it appears in a value: a map with string keys, a
// slice, a scalar, or time.Time. Packages call it from init for the types their cached values hold.
func Register(v any) {
	t := reflect.TypeOf(v)
	if t == nil {
		return
	}
	regMu.Lock()
	defer regMu.Unlock()
	regByT[t] = t.String()
	regByN[t.String()] = t
}

func init() {
	for _, v := range []any{false, "", 0, int8(0), int16(0), int32(0), int64(0), uint(0), uint8(0), uint16(0), uint32(0), uint64(0),
		float32(0), float64(0), time.Time{},
		map[string]any{}, []any{}, []map[string]any{}, map[string]string{}, []string{}, []int{}, []int64{}, []float64{}} {
		Register(v)
	}
}

var errNotStorable = errors.New("not storable")

func typeName(t reflect.Type) (string, error) {
	regMu.RLock()
	n, ok := regByT[t]
	regMu.RUnlock()
	if !ok {
		return "", fmt.Errorf("%w: type %s is not registered (cache.Register)", errNotStorable, t)
	}
	return n, nil
}

func encodeValue(v any) ([]byte, error) {
	tree, err := encodeTree(reflect.ValueOf(v))
	if err != nil {
		return nil, err
	}
	return json.Marshal(tree)
}

func encodeTree(v reflect.Value) (any, error) {
	if !v.IsValid() {
		return nil, nil
	}
	if v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil, nil
		}
		v = v.Elem()
	}
	t := v.Type()
	name, err := typeName(t)
	if err != nil {
		return nil, err
	}
	if t == timeType {
		b, err := v.Interface().(time.Time).MarshalText()
		return []any{name, string(b)}, err
	}
	switch t.Kind() {
	case reflect.Bool, reflect.String:
		return []any{name, v.Interface()}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return []any{name, strconv.FormatInt(v.Int(), 10)}, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return []any{name, strconv.FormatUint(v.Uint(), 10)}, nil
	case reflect.Float32, reflect.Float64:
		f := v.Float()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("%w: %v", errNotStorable, f)
		}
		return []any{name, strconv.FormatFloat(f, 'g', -1, 64)}, nil
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return nil, fmt.Errorf("%w: map key %s", errNotStorable, t.Key())
		}
		if v.IsNil() {
			return []any{name, nil}, nil
		}
		m := make(map[string]any, v.Len())
		it := v.MapRange()
		for it.Next() {
			e, err := encodeTree(it.Value())
			if err != nil {
				return nil, err
			}
			m[it.Key().String()] = e
		}
		return []any{name, m}, nil
	case reflect.Slice:
		if v.IsNil() {
			return []any{name, nil}, nil
		}
		a := make([]any, v.Len())
		for i := range a {
			e, err := encodeTree(v.Index(i))
			if err != nil {
				return nil, err
			}
			a[i] = e
		}
		return []any{name, a}, nil
	}
	return nil, fmt.Errorf("%w: kind %s", errNotStorable, t.Kind())
}

func decodeValue(b []byte) (any, error) {
	var tree any
	if err := json.Unmarshal(b, &tree); err != nil {
		return nil, err
	}
	if tree == nil {
		return nil, nil
	}
	v, err := decodeTree(tree)
	if err != nil {
		return nil, err
	}
	return v.Interface(), nil
}

// decodeTree rebuilds a [type, data] node. A nil node is the nil interface (the caller leaves the zero value).
func decodeTree(node any) (reflect.Value, error) {
	pair, ok := node.([]any)
	if !ok || len(pair) != 2 {
		return reflect.Value{}, errNotStorable
	}
	name, _ := pair[0].(string)
	regMu.RLock()
	t, ok := regByN[name]
	regMu.RUnlock()
	if !ok {
		return reflect.Value{}, fmt.Errorf("%w: type %q", errNotStorable, name)
	}
	data := pair[1]
	out := reflect.New(t).Elem()
	if t == timeType {
		s, _ := data.(string)
		var tm time.Time
		if err := tm.UnmarshalText([]byte(s)); err != nil {
			return reflect.Value{}, err
		}
		out.Set(reflect.ValueOf(tm))
		return out, nil
	}
	switch t.Kind() {
	case reflect.Bool:
		b, ok := data.(bool)
		if !ok {
			return reflect.Value{}, errNotStorable
		}
		out.SetBool(b)
	case reflect.String:
		s, ok := data.(string)
		if !ok {
			return reflect.Value{}, errNotStorable
		}
		out.SetString(s)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		s, _ := data.(string)
		n, err := strconv.ParseInt(s, 10, t.Bits())
		if err != nil {
			return reflect.Value{}, err
		}
		out.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		s, _ := data.(string)
		n, err := strconv.ParseUint(s, 10, t.Bits())
		if err != nil {
			return reflect.Value{}, err
		}
		out.SetUint(n)
	case reflect.Float32, reflect.Float64:
		s, _ := data.(string)
		f, err := strconv.ParseFloat(s, t.Bits())
		if err != nil {
			return reflect.Value{}, err
		}
		out.SetFloat(f)
	case reflect.Map:
		if data == nil {
			return out, nil
		}
		m, ok := data.(map[string]any)
		if !ok {
			return reflect.Value{}, errNotStorable
		}
		mv := reflect.MakeMapWithSize(t, len(m))
		for k, e := range m {
			ev, err := elem(t.Elem(), e)
			if err != nil {
				return reflect.Value{}, err
			}
			mv.SetMapIndex(reflect.ValueOf(k).Convert(t.Key()), ev)
		}
		out.Set(mv)
	case reflect.Slice:
		if data == nil {
			return out, nil
		}
		a, ok := data.([]any)
		if !ok {
			return reflect.Value{}, errNotStorable
		}
		sv := reflect.MakeSlice(t, len(a), len(a))
		for i, e := range a {
			ev, err := elem(t.Elem(), e)
			if err != nil {
				return reflect.Value{}, err
			}
			sv.Index(i).Set(ev)
		}
		out.Set(sv)
	default:
		return reflect.Value{}, errNotStorable
	}
	return out, nil
}

// elem decodes a container element into the container's element type et.
func elem(et reflect.Type, node any) (reflect.Value, error) {
	if node == nil {
		return reflect.Zero(et), nil
	}
	v, err := decodeTree(node)
	if err != nil {
		return reflect.Value{}, err
	}
	if !v.Type().AssignableTo(et) {
		return reflect.Value{}, fmt.Errorf("%w: %s in %s", errNotStorable, v.Type(), et)
	}
	if et.Kind() == reflect.Interface {
		w := reflect.New(et).Elem()
		w.Set(v)
		return w, nil
	}
	return v, nil
}
