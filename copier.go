package copier

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"unicode"
)

// These flags define options for tag handling
const (
	// Denotes that a destination field must be copied to. If copying fails then a panic will ensue.
	tagMust uint8 = 1 << iota

	// Denotes that the program should not panic when the must flag is on and
	// value is not copied. The program will return an error instead.
	tagNoPanic

	// Ignore a destination field from being copied to.
	tagIgnore

	// Denotes the fact that the field should be overridden, no matter if the IgnoreEmpty is set
	tagOverride

	// Denotes that the value as been copied
	hasCopied

	// Some default converter types for a nicer syntax
	String  string  = ""
	Bool    bool    = false
	Int     int     = 0
	Float32 float32 = 0
	Float64 float64 = 0
)

// Option sets copy options
type Option struct {
	// setting this value to true will ignore copying zero values of all the fields, including bools, as well as a
	// struct having all it's fields set to their zero values respectively (see IsZero() in reflect/value.go)
	IgnoreEmpty   bool
	CaseSensitive bool
	DeepCopy      bool
	Converters    []TypeConverter
	// Custom field name mappings to copy values with different names in `fromValue` and `toValue` types.
	// Examples can be found in `copier_field_name_mapping_test.go`.
	FieldNameMapping []FieldNameMapping
	// When set to true, all fields will be treated as if they have the "must" tag
	Must bool
	// When set to true, all fields will be treated as if they have the "nopanic" tag.
	// This only has an effect when Must is also true
	NoPanic bool
}

func (opt Option) converters() map[converterPair]TypeConverter {
	if len(opt.Converters) == 0 {
		return nil
	}
	var converters = map[converterPair]TypeConverter{}

	// save converters into map for faster lookup
	for i := range opt.Converters {
		pair := converterPair{
			SrcType: reflect.TypeOf(opt.Converters[i].SrcType),
			DstType: reflect.TypeOf(opt.Converters[i].DstType),
		}

		converters[pair] = opt.Converters[i]
	}

	return converters
}

type TypeConverter struct {
	SrcType interface{}
	DstType interface{}
	Fn      func(src interface{}) (dst interface{}, err error)
}

type converterPair struct {
	SrcType reflect.Type
	DstType reflect.Type
}

func (opt Option) fieldNameMapping() map[converterPair]FieldNameMapping {
	if len(opt.FieldNameMapping) == 0 {
		return nil
	}
	var mapping = map[converterPair]FieldNameMapping{}

	for i := range opt.FieldNameMapping {
		pair := converterPair{
			SrcType: reflect.TypeOf(opt.FieldNameMapping[i].SrcType),
			DstType: reflect.TypeOf(opt.FieldNameMapping[i].DstType),
		}

		mapping[pair] = opt.FieldNameMapping[i]
	}

	return mapping
}

type FieldNameMapping struct {
	SrcType interface{}
	DstType interface{}
	Mapping map[string]string
}

// Tag Flags
type flags struct {
	BitFlags  map[string]uint8
	SrcNames  tagNameMapping
	DestNames tagNameMapping
}

// Field Tag name mapping
type tagNameMapping struct {
	FieldNameToTag map[string]string
	TagToFieldName map[string]string
}

// Copy copy things
func Copy(toValue interface{}, fromValue interface{}) (err error) {
	return copier(toValue, fromValue, Option{})
}

// CopyWithOption copy with option
func CopyWithOption(toValue interface{}, fromValue interface{}, opt Option) (err error) {
	return copier(toValue, fromValue, opt)
}

// visit identifies a source reference (pointer, map or slice) that was
// already deep copied, so cyclic and shared references can be resolved
// to the same destination copy instead of being copied again.
type visit struct {
	typ reflect.Type
	ptr uintptr
	len int
}

// copyState tracks references already copied during a DeepCopy so that
// cyclic structures terminate and shared references stay shared in the copy.
type copyState struct {
	visited map[visit]reflect.Value
}

func newCopyState(opt Option) *copyState {
	if !opt.DeepCopy {
		return nil
	}
	return &copyState{visited: make(map[visit]reflect.Value)}
}

// canContainReferences reports whether a value of the given kind may
// eventually reference the pointer that points to it, i.e. whether it can
// take part in a reference cycle.
func canContainReferences(kind reflect.Kind) bool {
	switch kind {
	case reflect.Struct, reflect.Map, reflect.Slice, reflect.Array, reflect.Ptr, reflect.Interface:
		return true
	}
	return false
}

func copier(toValue interface{}, fromValue interface{}, opt Option) (err error) {
	_, err = copierInternal(toValue, fromValue, opt, newCopyState(opt))
	return err
}

// copierInternal copies fromValue into toValue and reports whether anything
// was actually copied, so callers can detect silently dropped values.
func copierInternal(toValue interface{}, fromValue interface{}, opt Option, state *copyState) (copied bool, err error) {
	var (
		isSlice    bool
		amount     = 1
		from       = indirect(reflect.ValueOf(fromValue))
		to         = indirect(reflect.ValueOf(toValue))
		converters = opt.converters()
		mappings   = opt.fieldNameMapping()
	)

	if !to.CanAddr() {
		return false, ErrInvalidCopyDestination
	}

	// Return is from value is invalid
	if !from.IsValid() {
		return false, ErrInvalidCopyFrom
	}

	// Remember the destination that corresponds to a source pointer, so a
	// later reference to the same pointer (e.g. a child pointing back to its
	// parent) resolves to the copy instead of being copied again endlessly.
	// The entry is removed once this pointer's copy is complete, so shared
	// (non-cyclic) references are still copied independently.
	if state != nil {
		if fromPtr := reflect.ValueOf(fromValue); fromPtr.Kind() == reflect.Ptr && !fromPtr.IsNil() {
			key := visit{typ: fromPtr.Type(), ptr: fromPtr.Pointer()}
			if _, ok := state.visited[key]; !ok {
				if toPtr := reflect.ValueOf(toValue); toPtr.Kind() == reflect.Ptr && !toPtr.IsNil() {
					switch {
					case toPtr.Type() == fromPtr.Type():
						state.visited[key] = toPtr
					case indirect(toPtr).IsValid() && indirect(toPtr).Type() == fromPtr.Type().Elem():
						state.visited[key] = indirect(toPtr)
					}
				}
			}
			defer delete(state.visited, key)
		}
	}

	fromType, isPtrFrom := indirectType(from.Type())
	toType, _ := indirectType(to.Type())

	if fromType.Kind() == reflect.Interface {
		fromType = reflect.TypeOf(from.Interface())
	}

	if toType.Kind() == reflect.Interface {
		toType, _ = indirectType(reflect.TypeOf(to.Interface()))
		oldTo := to
		to = reflect.New(reflect.TypeOf(to.Interface())).Elem()
		defer func() {
			oldTo.Set(to)
		}()
	}

	// Just set it if possible to assign for normal types
	if from.Kind() != reflect.Slice && from.Kind() != reflect.Struct && from.Kind() != reflect.Map && (from.Type().AssignableTo(to.Type()) || from.Type().ConvertibleTo(to.Type())) {
		if !isPtrFrom || !opt.DeepCopy {
			to.Set(from.Convert(to.Type()))
		} else {
			fromCopy := reflect.New(from.Type())
			fromCopy.Set(from.Elem())
			to.Set(fromCopy.Convert(to.Type()))
		}
		return true, nil
	}

	if from.Kind() != reflect.Slice && fromType.Kind() == reflect.Map && toType.Kind() == reflect.Map {
		if !fromType.Key().ConvertibleTo(toType.Key()) {
			return false, ErrMapKeyNotMatch
		}

		if state != nil {
			// DeepCopy: always detach the destination from the source map,
			// and resolve maps already copied (cyclic or shared references).
			if from.IsNil() {
				to.Set(reflect.Zero(to.Type()))
				return true, nil
			}
			fresh := reflect.MakeMapWithSize(toType, from.Len())
			if canContainReferences(toType.Key().Kind()) || canContainReferences(toType.Elem().Kind()) {
				key := visit{typ: from.Type(), ptr: from.Pointer()}
				if dst, ok := state.visited[key]; ok && dst.Type().AssignableTo(to.Type()) {
					to.Set(dst)
					return true, nil
				}
				state.visited[key] = fresh
				defer delete(state.visited, key)
			}
			to.Set(fresh)
		} else if to.IsNil() {
			to.Set(reflect.MakeMapWithSize(toType, from.Len()))
		}

		iter := from.MapRange()
		for iter.Next() {
			k := iter.Key()
			fromValue := iter.Value()
			toKey := indirect(reflect.New(toType.Key()))
			isSet, err := set(toKey, k, opt.DeepCopy, converters, state)
			if err != nil {
				return false, err
			}
			if !isSet {
				return false, fmt.Errorf("%w map, old key: %v, new key: %v", ErrNotSupported, k.Type(), toType.Key())
			}

			elemType := toType.Elem()
			if elemType.Kind() != reflect.Slice {
				elemType, _ = indirectType(elemType)
			}
			toValue := indirect(reflect.New(elemType))
			isSet, err = set(toValue, fromValue, opt.DeepCopy, converters, state)
			if err != nil {
				return false, err
			}
			if !isSet {
				valueCopied, err := copierInternal(toValue.Addr().Interface(), fromValue.Interface(), opt, state)
				if err != nil {
					return false, err
				}
				if !valueCopied && opt.DeepCopy && !triviallyEmpty(fromValue) {
					return false, fmt.Errorf("copier: %w, cannot copy map value of type %s to %s", ErrFieldTypeMismatch, fromValue.Type(), elemType)
				}
			}

			for {
				if elemType == toType.Elem() {
					to.SetMapIndex(toKey, toValue)
					break
				}
				elemType = reflect.PtrTo(elemType)
				toValue = toValue.Addr()
			}
		}
		return true, nil
	}

	if from.Kind() == reflect.Slice && to.Kind() == reflect.Slice {
		// Return directly if both slices are nil
		if from.IsNil() && to.IsNil() {
			return true, nil
		}
		if state != nil {
			// DeepCopy: always allocate a fresh backing array so the copy
			// never shares memory with the source (or a previous destination),
			// no matter how the destination was initialized.
			if from.IsNil() {
				to.Set(reflect.Zero(to.Type()))
				return true, nil
			}
			track := from.Len() > 0 && canContainReferences(to.Type().Elem().Kind())
			if track {
				key := visit{typ: from.Type(), ptr: from.Pointer(), len: from.Len()}
				if dst, ok := state.visited[key]; ok && dst.Type().AssignableTo(to.Type()) {
					to.Set(dst)
					return true, nil
				}
				slice := reflect.MakeSlice(to.Type(), from.Len(), from.Len())
				state.visited[key] = slice
				defer delete(state.visited, key)
				to.Set(slice)
			} else {
				to.Set(reflect.MakeSlice(to.Type(), from.Len(), from.Len()))
			}
		} else if to.IsNil() {
			slice := reflect.MakeSlice(reflect.SliceOf(to.Type().Elem()), from.Len(), from.Cap())
			to.Set(slice)
		}
		if fromType.ConvertibleTo(toType) {
			for i := 0; i < from.Len(); i++ {
				if to.Len() < i+1 {
					to.Set(reflect.Append(to, reflect.New(to.Type().Elem()).Elem()))
				}
				isSet, err := set(to.Index(i), from.Index(i), opt.DeepCopy, converters, state)
				if err != nil {
					return false, err
				}
				if !isSet {
					elemCopied, err := copierInternal(to.Index(i).Addr().Interface(), from.Index(i).Interface(), opt, state)
					if err != nil {
						if !opt.DeepCopy {
							// ignore error while copy slice element
							continue
						}
						return false, err
					}
					if !elemCopied && opt.DeepCopy && !triviallyEmpty(from.Index(i)) {
						return false, fmt.Errorf("copier: %w, cannot copy slice element of type %s to %s", ErrFieldTypeMismatch, from.Index(i).Type(), to.Type().Elem())
					}
				}
			}

			if to.Len() > from.Len() {
				to.SetLen(from.Len())
			}

			return true, nil
		}
	}

	if fromType.Kind() != reflect.Struct || toType.Kind() != reflect.Struct {
		// skip not supported type
		return false, nil
	}

	if len(converters) > 0 {
		if ok, e := set(to, from, opt.DeepCopy, converters, state); e == nil && ok {
			// converter supported
			return true, nil
		}
	}

	if from.Kind() == reflect.Slice || to.Kind() == reflect.Slice {
		isSlice = true
		if from.Kind() == reflect.Slice {
			amount = from.Len()
			if state != nil && to.Kind() == reflect.Slice {
				// DeepCopy: detach the destination slice from the source,
				// whatever shape the destination was initialized with.
				if from.IsNil() {
					to.Set(reflect.Zero(to.Type()))
				} else {
					to.Set(reflect.MakeSlice(to.Type(), 0, amount))
				}
			}
		}
	}

	copiedAny := false
	for i := 0; i < amount; i++ {
		var dest, source reflect.Value

		if isSlice {
			// source
			if from.Kind() == reflect.Slice {
				source = indirect(from.Index(i))
			} else {
				source = indirect(from)
			}
			// dest
			dest = indirect(reflect.New(toType).Elem())
		} else {
			source = indirect(from)
			dest = indirect(to)
		}

		if len(converters) > 0 {
			if ok, e := set(dest, source, opt.DeepCopy, converters, state); e == nil && ok {
				if isSlice {
					// FIXME: maybe should check the other types?
					if to.Type().Elem().Kind() == reflect.Ptr {
						to.Index(i).Set(dest.Addr())
					} else {
						if to.Len() < i+1 {
							reflect.Append(to, dest)
						} else {
							to.Index(i).Set(dest)
						}
					}
				} else {
					to.Set(dest)
				}

				copiedAny = true
				continue
			}
		}

		destKind := dest.Kind()
		initDest := false
		if destKind == reflect.Interface {
			initDest = true
			dest = indirect(reflect.New(toType))
		}

		var flgs flags
		flgs, err = getFlags(dest, source, toType, fromType, opt)
		if err != nil {
			return false, err
		}

		// check source
		if source.IsValid() {
			if copyUnexportedStructFields(dest, source) {
				copiedAny = true
			}

			plan := getStructPlan(toType, fromType, flgs, mappings, opt)

			// Copy from source field to dest field or method
			for i := range plan.fields {
				fieldPlan := &plan.fields[i]

				fromField := fieldByIndexOrZeroValue(source, fieldPlan.srcIndex)
				if fromField.IsValid() && !shouldIgnore(fromField, fieldPlan.flags, opt.IgnoreEmpty) {
					// process for nested anonymous field
					destFieldNotSet := false
					if fieldPlan.destInitIndex != nil {
						// only initialize parent embedded struct pointer in the path
						for idx := range fieldPlan.destInitIndex[:len(fieldPlan.destInitIndex)-1] {
							destField := dest.FieldByIndex(fieldPlan.destInitIndex[:idx+1])

							if destField.Kind() != reflect.Ptr {
								continue
							}

							if !destField.IsNil() {
								continue
							}
							if !destField.CanSet() {
								destFieldNotSet = true
								break
							}

							// destField is a nil pointer that can be set
							newValue := reflect.New(destField.Type().Elem())
							destField.Set(newValue)
						}
					}

					if destFieldNotSet {
						break
					}

					toField := fieldByIndexOrZeroValue(dest, fieldPlan.destIndex)
					if toField.IsValid() {
						if toField.CanSet() {
							isSet, err := set(toField, fromField, opt.DeepCopy, converters, state)
							if err != nil {
								return false, err
							}
							if !isSet {
								fieldCopied, err := copierInternal(toField.Addr().Interface(), fromField.Interface(), opt, state)
								if err != nil {
									return false, err
								}
								if !fieldCopied {
									if opt.DeepCopy && !triviallyEmpty(fromField) {
										return false, fmt.Errorf("copier: %w, cannot copy field %s of type %s to %s", ErrFieldTypeMismatch, fieldPlan.destName, fromField.Type(), toField.Type())
									}
								} else {
									copiedAny = true
								}
							} else {
								copiedAny = true
							}
							if fieldPlan.flags != 0 {
								// Note that a copy was made
								flgs.BitFlags[fieldPlan.name] = fieldPlan.flags | hasCopied
							}
						}
					} else {
						// try to set to method
						var toMethod reflect.Value
						if dest.CanAddr() && fieldPlan.destMethod >= 0 {
							toMethod = dest.Addr().Method(fieldPlan.destMethod)
						} else if fieldPlan.destMethodVal >= 0 {
							toMethod = dest.Method(fieldPlan.destMethodVal)
						}

						if toMethod.IsValid() && fieldPlan.destMethodArg != nil && fromField.Type().AssignableTo(fieldPlan.destMethodArg) {
							toMethod.Call([]reflect.Value{fromField})
						}
					}
				}
			}

			// Copy from from method to dest field
			for i := range plan.methods {
				methodPlan := &plan.methods[i]
				var fromMethod reflect.Value
				if source.CanAddr() && methodPlan.srcMethodPtr >= 0 {
					fromMethod = source.Addr().Method(methodPlan.srcMethodPtr)
				} else if methodPlan.srcMethodVal >= 0 {
					fromMethod = source.Method(methodPlan.srcMethodVal)
				}

				if fromMethod.IsValid() && !shouldIgnore(fromMethod, methodPlan.flags, opt.IgnoreEmpty) {
					if toField := fieldByIndexOrZeroValue(dest, methodPlan.destIndex); toField.IsValid() && toField.CanSet() {
						values := fromMethod.Call([]reflect.Value{})
						if len(values) >= 1 {
							if ok, _ := set(toField, values[0], opt.DeepCopy, converters, state); ok {
								copiedAny = true
							}
						}
					}
				}
			}
		}

		if isSlice && to.Kind() == reflect.Slice {
			if dest.Addr().Type().AssignableTo(to.Type().Elem()) {
				if to.Len() < i+1 {
					to.Set(reflect.Append(to, dest.Addr()))
				} else {
					isSet, err := set(to.Index(i), dest.Addr(), opt.DeepCopy, converters, state)
					if err != nil {
						return false, err
					}
					if !isSet {
						_, err = copierInternal(to.Index(i).Addr().Interface(), dest.Addr().Interface(), opt, state)
						if err != nil {
							if !opt.DeepCopy {
								// ignore error while copy slice element
								continue
							}
							return false, err
						}
					}
				}
			} else if dest.Type().AssignableTo(to.Type().Elem()) {
				if to.Len() < i+1 {
					to.Set(reflect.Append(to, dest))
				} else {
					isSet, err := set(to.Index(i), dest, opt.DeepCopy, converters, state)
					if err != nil {
						return false, err
					}
					if !isSet {
						_, err = copierInternal(to.Index(i).Addr().Interface(), dest.Interface(), opt, state)
						if err != nil {
							if !opt.DeepCopy {
								// ignore error while copy slice element
								continue
							}
							return false, err
						}
					}
				}
			}
		} else if initDest {
			to.Set(dest)
		}

		if err = checkBitFlags(flgs.BitFlags); err != nil {
			return false, err
		}
	}

	return copiedAny || amount == 0, nil
}

// triviallyEmpty reports whether v holds no data, so failing to copy it
// does not silently drop anything.
func triviallyEmpty(v reflect.Value) bool {
	if !v.IsValid() {
		return true
	}
	switch v.Kind() {
	case reflect.Slice, reflect.Map, reflect.Array, reflect.String:
		return v.Len() == 0
	case reflect.Ptr, reflect.Interface:
		return v.IsNil()
	}
	return v.IsZero()
}

func getFieldNamesMapping(mappings map[converterPair]FieldNameMapping, fromType reflect.Type, toType reflect.Type) map[string]string {
	var fieldNamesMapping map[string]string

	if len(mappings) > 0 {
		pair := converterPair{
			SrcType: fromType,
			DstType: toType,
		}
		if v, ok := mappings[pair]; ok {
			fieldNamesMapping = v.Mapping
		}
	}
	return fieldNamesMapping
}

// structPlan precomputes how fields and methods are copied between a pair
// of struct types, so copying many values of the same types does not
// repeat name resolution.
type structPlan struct {
	fields  []fieldCopyPlan
	methods []methodCopyPlan
}

type fieldCopyPlan struct {
	name          string
	destName      string
	flags         uint8
	srcIndex      []int // nil: no matching source field
	destIndex     []int // nil: no matching dest field
	destInitIndex []int // case-sensitive dest path used to initialize embedded pointers
	destMethod    int   // method index on PtrTo(toType), -1 if none
	destMethodVal int   // method index on toType, -1 if none
	destMethodArg reflect.Type
}

type methodCopyPlan struct {
	name         string
	flags        uint8
	srcMethodPtr int // method index on PtrTo(fromType), -1 if none
	srcMethodVal int // method index on fromType, -1 if none
	destIndex    []int
}

type structPlanKey struct {
	toType, fromType reflect.Type
	caseSensitive    bool
	must, noPanic    bool
}

var structPlanLock sync.RWMutex
var structPlanMap = make(map[structPlanKey]*structPlan)

func getStructPlan(toType, fromType reflect.Type, flgs flags, mappings map[converterPair]FieldNameMapping, opt Option) *structPlan {
	// Field name mappings are call specific, do not cache plans using them.
	if len(mappings) > 0 {
		return buildStructPlan(toType, fromType, flgs, mappings, opt)
	}

	key := structPlanKey{
		toType:        toType,
		fromType:      fromType,
		caseSensitive: opt.CaseSensitive,
		must:          opt.Must,
		noPanic:       opt.NoPanic,
	}

	structPlanLock.RLock()
	plan, ok := structPlanMap[key]
	structPlanLock.RUnlock()
	if ok {
		return plan
	}

	plan = buildStructPlan(toType, fromType, flgs, mappings, opt)

	structPlanLock.Lock()
	structPlanMap[key] = plan
	structPlanLock.Unlock()
	return plan
}

func buildStructPlan(toType, fromType reflect.Type, flgs flags, mappings map[converterPair]FieldNameMapping, opt Option) *structPlan {
	plan := &structPlan{}
	fieldNamesMapping := getFieldNamesMapping(mappings, fromType, toType)

	for _, field := range deepFields(fromType) {
		name := field.Name

		// Get bit flags for field
		fieldFlags := flgs.BitFlags[name]

		// Check if we should ignore copying
		if (fieldFlags & tagIgnore) != 0 {
			continue
		}

		srcFieldName, destFieldName := getFieldName(name, flgs, fieldNamesMapping)

		fieldPlan := fieldCopyPlan{
			name:          name,
			destName:      destFieldName,
			flags:         fieldFlags,
			destMethod:    -1,
			destMethodVal: -1,
		}
		fieldPlan.srcIndex, _ = cachedFieldIndex(fromType, srcFieldName, true)
		fieldPlan.destIndex, _ = cachedFieldIndex(toType, destFieldName, opt.CaseSensitive)
		fieldPlan.destInitIndex, _ = cachedFieldIndex(toType, destFieldName, true)

		if fieldPlan.destIndex == nil {
			// the value may be set through a method on the destination
			if method, ok := reflect.PtrTo(toType).MethodByName(destFieldName); ok && method.Type.NumIn() == 2 {
				fieldPlan.destMethod = method.Index
				fieldPlan.destMethodArg = method.Type.In(1)
			}
			if method, ok := toType.MethodByName(destFieldName); ok && method.Type.NumIn() == 2 {
				fieldPlan.destMethodVal = method.Index
				if fieldPlan.destMethodArg == nil {
					fieldPlan.destMethodArg = method.Type.In(1)
				}
			}
		}

		plan.fields = append(plan.fields, fieldPlan)
	}

	for _, field := range deepFields(toType) {
		name := field.Name
		srcFieldName, destFieldName := getFieldName(name, flgs, fieldNamesMapping)

		methodPlan := methodCopyPlan{
			name:         name,
			flags:        flgs.BitFlags[name],
			srcMethodPtr: -1,
			srcMethodVal: -1,
		}
		if method, ok := reflect.PtrTo(fromType).MethodByName(srcFieldName); ok && method.Type.NumIn() == 1 && method.Type.NumOut() == 1 {
			methodPlan.srcMethodPtr = method.Index
		}
		if method, ok := fromType.MethodByName(srcFieldName); ok && method.Type.NumIn() == 1 && method.Type.NumOut() == 1 {
			methodPlan.srcMethodVal = method.Index
		}
		if methodPlan.srcMethodPtr < 0 && methodPlan.srcMethodVal < 0 {
			continue
		}
		methodPlan.destIndex, _ = cachedFieldIndex(toType, destFieldName, opt.CaseSensitive)
		if methodPlan.destIndex == nil {
			continue
		}

		plan.methods = append(plan.methods, methodPlan)
	}

	return plan
}

// fieldByIndexOrZeroValue resolves index on v, returning a zero Value when
// the path cannot be resolved (e.g. through a nil embedded pointer).
func fieldByIndexOrZeroValue(v reflect.Value, index []int) (value reflect.Value) {
	if index == nil {
		return reflect.Value{}
	}
	defer func() {
		if err := recover(); err != nil {
			value = reflect.Value{}
		}
	}()
	return v.FieldByIndex(index)
}

func fieldByNameOrZeroValue(source reflect.Value, fieldName string) (value reflect.Value) {
	defer func() {
		if err := recover(); err != nil {
			value = reflect.Value{}
		}
	}()

	index, _ := cachedFieldIndex(source.Type(), fieldName, true)
	if index == nil {
		return reflect.Value{}
	}
	return source.FieldByIndex(index)
}

func copyUnexportedStructFields(to, from reflect.Value) (copied bool) {
	if from.Kind() != reflect.Struct || to.Kind() != reflect.Struct || !from.Type().AssignableTo(to.Type()) {
		return false
	}

	// nothing to do if the struct has no unexported fields
	hasUnexported := false
	for i := 0; i < to.NumField(); i++ {
		if to.Type().Field(i).PkgPath != "" {
			hasUnexported = true
			break
		}
	}
	if !hasUnexported {
		return false
	}

	// create a shallow copy of 'to' to get all fields
	tmp := indirect(reflect.New(to.Type()))
	tmp.Set(from)

	// revert exported fields
	for i := 0; i < to.NumField(); i++ {
		if tmp.Field(i).CanSet() {
			tmp.Field(i).Set(to.Field(i))
		}
	}
	to.Set(tmp)
	return true
}

func shouldIgnore(v reflect.Value, bitFlags uint8, ignoreEmpty bool) bool {
	return ignoreEmpty && bitFlags&tagOverride == 0 && v.IsZero()
}

// flagsCacheKey identifies the parsed tag flags for a pair of types.
type flagsCacheKey struct {
	toType, fromType reflect.Type
	must, noPanic    bool
}

var flagsCacheLock sync.RWMutex
var flagsCacheMap = make(map[flagsCacheKey]flags)

// fieldLookup identifies a field resolution on a given type.
type fieldLookup struct {
	typ           reflect.Type
	name          string
	caseSensitive bool
}

var fieldLookupLock sync.RWMutex
var fieldLookupMap = make(map[fieldLookup][]int)

// cachedFieldIndex resolves name to a field index path on typ, caching the
// result. A nil path with ok=true means the field does not exist.
func cachedFieldIndex(typ reflect.Type, name string, caseSensitive bool) (index []int, ok bool) {
	key := fieldLookup{typ: typ, name: name, caseSensitive: caseSensitive}

	fieldLookupLock.RLock()
	index, ok = fieldLookupMap[key]
	fieldLookupLock.RUnlock()
	if ok {
		return index, true
	}

	index = resolveFieldIndex(typ, name, caseSensitive)

	fieldLookupLock.Lock()
	fieldLookupMap[key] = index
	fieldLookupLock.Unlock()
	return index, true
}

func resolveFieldIndex(typ reflect.Type, name string, caseSensitive bool) []int {
	if caseSensitive {
		if field, found := typ.FieldByName(name); found {
			return field.Index
		}
		return nil
	}

	// For case-insensitive matching, prioritize exported fields
	// First try exact match (might be the exported field)
	if field, found := typ.FieldByName(name); found {
		return field.Index
	}

	// If exact match fails, perform case-insensitive matching
	// but prioritize exported fields while preserving promoted-field lookup.
	var candidateFields []reflect.StructField

	for _, fieldType := range reflect.VisibleFields(typ) {
		if strings.EqualFold(fieldType.Name, name) {
			candidateFields = append(candidateFields, fieldType)
		}
	}

	// If there are multiple candidate fields, prioritize exported ones
	for _, candidate := range candidateFields {
		if candidate.IsExported() {
			return candidate.Index
		}
	}

	// If no exported field found, return the first match (preserve original behavior)
	if len(candidateFields) > 0 {
		return candidateFields[0].Index
	}

	// If no match found, return nil
	return nil
}

var deepFieldsLock sync.RWMutex
var deepFieldsMap = make(map[reflect.Type][]reflect.StructField)

func deepFields(reflectType reflect.Type) []reflect.StructField {
	deepFieldsLock.RLock()
	cache, ok := deepFieldsMap[reflectType]
	deepFieldsLock.RUnlock()
	if ok {
		return cache
	}
	var res []reflect.StructField
	if reflectType, _ = indirectType(reflectType); reflectType.Kind() == reflect.Struct {
		fields := make([]reflect.StructField, 0, reflectType.NumField())

		for i := 0; i < reflectType.NumField(); i++ {
			v := reflectType.Field(i)
			// PkgPath is the package path that qualifies a lower case (unexported)
			// field name. It is empty for upper case (exported) field names.
			// See https://golang.org/ref/spec#Uniqueness_of_identifiers
			if v.PkgPath == "" {
				fields = append(fields, v)
				if v.Anonymous {
					// also consider fields of anonymous fields as fields of the root
					fields = append(fields, deepFields(v.Type)...)
				}
			}
		}
		res = fields
	}

	deepFieldsLock.Lock()
	deepFieldsMap[reflectType] = res
	deepFieldsLock.Unlock()
	return res
}

func indirect(reflectValue reflect.Value) reflect.Value {
	for reflectValue.Kind() == reflect.Ptr {
		reflectValue = reflectValue.Elem()
	}
	return reflectValue
}

func indirectType(reflectType reflect.Type) (_ reflect.Type, isPtr bool) {
	for reflectType.Kind() == reflect.Ptr || reflectType.Kind() == reflect.Slice {
		reflectType = reflectType.Elem()
		isPtr = true
	}
	return reflectType, isPtr
}

func set(to, from reflect.Value, deepCopy bool, converters map[converterPair]TypeConverter, state *copyState) (bool, error) {
	if !from.IsValid() {
		return true, nil
	}
	if len(converters) > 0 {
		if ok, err := lookupAndCopyWithConverter(to, from, converters); err != nil {
			return false, err
		} else if ok {
			return true, nil
		}
	}

	if state != nil && from.Kind() == reflect.Ptr && !from.IsNil() {
		// The source pointer was already copied: reuse that copy so cyclic
		// references terminate and shared references stay shared.
		if dst, ok := state.visited[visit{typ: from.Type(), ptr: from.Pointer()}]; ok {
			if dst.Type().AssignableTo(to.Type()) {
				to.Set(dst)
				return true, nil
			}
			if dst.Kind() == reflect.Ptr && !dst.IsNil() && dst.Elem().Type().AssignableTo(to.Type()) {
				to.Set(dst.Elem())
				return true, nil
			}
		}
	}

	if to.Kind() == reflect.Ptr {
		// set `to` to nil if from is nil
		if from.Kind() == reflect.Ptr && from.IsNil() {
			to.Set(reflect.Zero(to.Type()))
			return true, nil
		} else if to.IsNil() {
			// `from`         -> `to`
			// sql.NullString -> *string
			if fromValuer, ok := driverValuer(from); ok {
				v, err := fromValuer.Value()
				if err != nil {
					return true, nil
				}
				// if `from` is not valid do nothing with `to`
				if v == nil {
					return true, nil
				}
			}
			// allocate new `to` variable with default value (eg. *string -> new(string))
			to.Set(reflect.New(to.Type().Elem()))
			if state != nil && from.Kind() == reflect.Ptr && !from.IsNil() && canContainReferences(from.Type().Elem().Kind()) {
				state.visited[visit{typ: from.Type(), ptr: from.Pointer()}] = to
			}
		} else if from.Kind() != reflect.Ptr && from.IsZero() {
			to.Set(reflect.Zero(to.Type()))
			return true, nil
		}
		// depointer `to`
		to = to.Elem()
	}

	if deepCopy {
		toKind := to.Kind()
		if toKind == reflect.Interface && to.IsNil() {
			if reflect.TypeOf(from.Interface()) != nil {
				to.Set(reflect.New(reflect.TypeOf(from.Interface())).Elem())
				toKind = reflect.TypeOf(to.Interface()).Kind()
			}
		}
		if from.Kind() == reflect.Ptr && from.IsNil() {
			to.Set(reflect.Zero(to.Type()))
			return true, nil
		}
		if _, ok := to.Addr().Interface().(sql.Scanner); !ok && (toKind == reflect.Struct || toKind == reflect.Map || toKind == reflect.Slice) {
			return false, nil
		}
	}

	// try convert directly
	if from.Type().ConvertibleTo(to.Type()) {
		to.Set(from.Convert(to.Type()))
		return true, nil
	}

	// try Scanner
	if toScanner, ok := to.Addr().Interface().(sql.Scanner); ok {
		// `from`  -> `to`
		// *string -> sql.NullString
		if from.Kind() == reflect.Ptr {
			// if `from` is nil do nothing with `to`
			if from.IsNil() {
				return true, nil
			}
			// depointer `from`
			from = indirect(from)
		}
		// `from` -> `to`
		// string -> sql.NullString
		// set `to` by invoking method Scan(`from`)
		err := toScanner.Scan(from.Interface())
		if err == nil {
			return true, nil
		}
	}

	// try Valuer
	if fromValuer, ok := driverValuer(from); ok {
		// `from`         -> `to`
		// sql.NullString -> string
		v, err := fromValuer.Value()
		if err != nil {
			return false, nil
		}
		// if `from` is not valid do nothing with `to`
		if v == nil {
			return true, nil
		}
		rv := reflect.ValueOf(v)
		if rv.Type().AssignableTo(to.Type()) {
			to.Set(rv)
			return true, nil
		}
		if to.CanSet() && rv.Type().ConvertibleTo(to.Type()) {
			to.Set(rv.Convert(to.Type()))
			return true, nil
		}
		return false, nil
	}

	// from is ptr
	if from.Kind() == reflect.Ptr {
		return set(to, from.Elem(), deepCopy, converters, state)
	}

	return false, nil
}

// lookupAndCopyWithConverter looks up the type pair, on success the TypeConverter Fn func is called to copy src to dst field.
func lookupAndCopyWithConverter(to, from reflect.Value, converters map[converterPair]TypeConverter) (copied bool, err error) {
	pair := converterPair{
		SrcType: from.Type(),
		DstType: to.Type(),
	}

	if cnv, ok := converters[pair]; ok {
		result, err := cnv.Fn(from.Interface())
		if err != nil {
			return false, err
		}

		if result != nil {
			to.Set(reflect.ValueOf(result))
		} else {
			// in case we've got a nil value to copy
			to.Set(reflect.Zero(to.Type()))
		}

		return true, nil
	}

	return false, nil
}

// parseTags Parses struct tags and returns uint8 bit flags.
func parseTags(tag string) (flg uint8, name string, err error) {
	for _, t := range strings.Split(tag, ",") {
		switch t {
		case "-":
			flg = tagIgnore
			return
		case "must":
			flg = flg | tagMust
		case "nopanic":
			flg = flg | tagNoPanic
		case "override":
			flg = flg | tagOverride
		default:
			if unicode.IsUpper([]rune(t)[0]) {
				name = strings.TrimSpace(t)
			} else {
				err = ErrFieldNameTagStartNotUpperCase
			}
		}
	}
	return
}

// getTagFlags Parses struct tags for bit flags, field name.
func getFlags(dest, src reflect.Value, toType, fromType reflect.Type, opt Option) (flags, error) {
	if dest.IsValid() && src.IsValid() {
		key := flagsCacheKey{toType: toType, fromType: fromType, must: opt.Must, noPanic: opt.NoPanic}

		flagsCacheLock.RLock()
		cached, ok := flagsCacheMap[key]
		flagsCacheLock.RUnlock()
		if ok {
			return cloneFlags(cached), nil
		}

		parsed, err := parseFlags(dest, src, toType, fromType, opt)
		if err != nil {
			return flags{}, err
		}

		flagsCacheLock.Lock()
		flagsCacheMap[key] = parsed
		flagsCacheLock.Unlock()
		return cloneFlags(parsed), nil
	}

	return parseFlags(dest, src, toType, fromType, opt)
}

// cloneFlags returns a copy of flgs whose mutable bit flags map is not
// shared with the cache.
func cloneFlags(flgs flags) flags {
	if flgs.BitFlags != nil {
		bitFlags := make(map[string]uint8, len(flgs.BitFlags))
		for name, bits := range flgs.BitFlags {
			bitFlags[name] = bits
		}
		flgs.BitFlags = bitFlags
	}
	return flgs
}

// parseFlags Parses struct tags for bit flags, field name.
func parseFlags(dest, src reflect.Value, toType, fromType reflect.Type, opt Option) (flags, error) {
	flgs := flags{}

	mustOpt := opt.Must
	noPanicOpt := opt.NoPanic
	if mustOpt || noPanicOpt {
		flgs.BitFlags = map[string]uint8{}
	}

	var toTypeFields, fromTypeFields []reflect.StructField
	if dest.IsValid() {
		toTypeFields = deepFields(toType)
	}
	if src.IsValid() {
		fromTypeFields = deepFields(fromType)
	}

	// Get a list dest of tags
	for _, field := range toTypeFields {
		tags := field.Tag.Get("copier")
		if tags != "" {
			var name string
			var err error
			var bits uint8
			if bits, name, err = parseTags(tags); err != nil {
				return flags{}, err
			}
			if flgs.BitFlags == nil {
				flgs.BitFlags = map[string]uint8{}
			}
			flgs.BitFlags[field.Name] = bits
			if name != "" {
				if flgs.DestNames.FieldNameToTag == nil {
					flgs.DestNames.FieldNameToTag = map[string]string{}
					flgs.DestNames.TagToFieldName = map[string]string{}
				}
				flgs.DestNames.FieldNameToTag[field.Name] = name
				flgs.DestNames.TagToFieldName[name] = field.Name
			}
		}

		// Apply default flags
		if mustOpt {
			flgs.BitFlags[field.Name] = flgs.BitFlags[field.Name] | tagMust
		}
		if noPanicOpt {
			flgs.BitFlags[field.Name] = flgs.BitFlags[field.Name] | tagNoPanic
		}
	}

	// Get a list source of tags
	for _, field := range fromTypeFields {
		tags := field.Tag.Get("copier")
		if tags != "" {
			var name string
			var err error

			if _, name, err = parseTags(tags); err != nil {
				return flags{}, err
			} else if name != "" {
				if flgs.SrcNames.FieldNameToTag == nil {
					flgs.SrcNames.FieldNameToTag = map[string]string{}
					flgs.SrcNames.TagToFieldName = map[string]string{}
				}
				flgs.SrcNames.FieldNameToTag[field.Name] = name
				flgs.SrcNames.TagToFieldName[name] = field.Name
			}
		}
	}

	return flgs, nil
}

// checkBitFlags Checks flags for error or panic conditions.
func checkBitFlags(flagsList map[string]uint8) (err error) {
	// Check flag conditions were met
	for name, flgs := range flagsList {
		if flgs&hasCopied == 0 {
			switch {
			case flgs&tagMust != 0 && flgs&tagNoPanic != 0:
				err = fmt.Errorf("field %s has must tag but was not copied", name)
				return
			case flgs&(tagMust) != 0:
				panic(fmt.Sprintf("Field %s has must tag but was not copied", name))
			}
		}
	}
	return
}

func getFieldName(fieldName string, flgs flags, fieldNameMapping map[string]string) (srcFieldName string, destFieldName string) {
	// get dest field name
	if name, ok := fieldNameMapping[fieldName]; ok {
		srcFieldName = fieldName
		destFieldName = name
		return
	}

	if srcTagName, ok := flgs.SrcNames.FieldNameToTag[fieldName]; ok {
		destFieldName = srcTagName
		if destTagName, ok := flgs.DestNames.TagToFieldName[srcTagName]; ok {
			destFieldName = destTagName
		}
	} else {
		if destTagName, ok := flgs.DestNames.TagToFieldName[fieldName]; ok {
			destFieldName = destTagName
		}
	}
	if destFieldName == "" {
		destFieldName = fieldName
	}

	// get source field name
	if destTagName, ok := flgs.DestNames.FieldNameToTag[fieldName]; ok {
		srcFieldName = destTagName
		if srcField, ok := flgs.SrcNames.TagToFieldName[destTagName]; ok {
			srcFieldName = srcField
		}
	} else {
		if srcField, ok := flgs.SrcNames.TagToFieldName[fieldName]; ok {
			srcFieldName = srcField
		}
	}

	if srcFieldName == "" {
		srcFieldName = fieldName
	}
	return
}

func driverValuer(v reflect.Value) (i driver.Valuer, ok bool) {
	if !v.CanAddr() {
		i, ok = v.Interface().(driver.Valuer)
		return
	}

	i, ok = v.Addr().Interface().(driver.Valuer)
	return
}
