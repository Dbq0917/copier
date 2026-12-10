package copier

import (
	"fmt"
	"math"
	"reflect"
)

type numericRangeError struct {
	SourceType reflect.Type
	TargetType reflect.Type
	Value      interface{}
	Reason     string
}

func (err *numericRangeError) Error() string {
	return fmt.Sprintf("%s: cannot convert %s value %v to %s: %s",
		ErrNumericRange.Error(),
		err.SourceType, err.Value, err.TargetType, err.Reason)
}

func (err *numericRangeError) Unwrap() error {
	return ErrNumericRange
}

func newNumericRangeError(targetType reflect.Type, source reflect.Value, reason string) error {
	var value interface{}
	if source.IsValid() && source.CanInterface() {
		value = source.Interface()
	}
	return &numericRangeError{
		SourceType: source.Type(),
		TargetType: targetType,
		Value:      value,
		Reason:     reason,
	}
}

func convertNumericValue(targetType reflect.Type, source reflect.Value) (reflect.Value, error) {
	sourceKind := source.Kind()
	targetKind := targetType.Kind()

	if !isRealNumericKind(sourceKind) || !isRealNumericKind(targetKind) {
		return source.Convert(targetType), nil
	}
	if source.Type() == targetType || source.Type().AssignableTo(targetType) {
		return source, nil
	}
	if err := checkNumericRange(targetType, source); err != nil {
		return reflect.Value{}, err
	}
	return source.Convert(targetType), nil
}

func isRealNumericKind(kind reflect.Kind) bool {
	switch kind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}

func checkNumericRange(targetType reflect.Type, source reflect.Value) error {
	switch source.Kind() {
	case reflect.Float32, reflect.Float64:
		value := source.Float()
		switch targetType.Kind() {
		case reflect.Float32, reflect.Float64:
			return checkFloatToFloat(targetType, source, value)
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			return checkFloatToInteger(targetType, source, value)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if isIntegerKind(targetType.Kind()) {
			return checkSignedIntegerToInteger(targetType, source, source.Int())
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		if isIntegerKind(targetType.Kind()) {
			return checkUnsignedIntegerToInteger(targetType, source, source.Uint())
		}
	}
	return nil
}

func isIntegerKind(kind reflect.Kind) bool {
	switch kind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return true
	default:
		return false
	}
}

func checkFloatToFloat(targetType reflect.Type, source reflect.Value, value float64) error {
	if targetType.Kind() == reflect.Float64 || math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}

	converted := float32(value)
	if value != 0 && converted == 0 {
		return newNumericRangeError(targetType, source, "value is smaller than the smallest non-zero float32")
	}
	if math.IsInf(float64(converted), 0) {
		return newNumericRangeError(targetType, source, "value exceeds the finite float32 range")
	}
	return nil
}

func checkFloatToInteger(targetType reflect.Type, source reflect.Value, value float64) error {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return newNumericRangeError(targetType, source, "non-finite value cannot be represented as an integer")
	}

	truncated := math.Trunc(value)
	if truncated == 0 && value != 0 {
		return newNumericRangeError(targetType, source, "non-zero value is smaller than one integer unit")
	}

	bits := targetType.Bits()
	switch targetType.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if bits == 64 {
			if truncated < float64(math.MinInt64) || truncated >= math.Ldexp(1, 63) {
				return newNumericRangeError(targetType, source, "value is outside the signed integer range")
			}
			return nil
		}
		minimum := -int64(1 << (bits - 1))
		maximum := int64(1<<(bits-1) - 1)
		if truncated < float64(minimum) || truncated > float64(maximum) {
			return newNumericRangeError(targetType, source, "value is outside the signed integer range")
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		if value < 0 {
			return newNumericRangeError(targetType, source, "negative value cannot be represented as an unsigned integer")
		}
		upperExclusive := math.Ldexp(1, bits)
		if truncated >= upperExclusive {
			return newNumericRangeError(targetType, source, "value is outside the unsigned integer range")
		}
	}
	return nil
}

func checkSignedIntegerToInteger(targetType reflect.Type, source reflect.Value, value int64) error {
	bits := targetType.Bits()
	if targetType.Kind() >= reflect.Uint && targetType.Kind() <= reflect.Uintptr {
		if value < 0 || uint64(value) > unsignedIntegerMaximum(bits) {
			return newNumericRangeError(targetType, source, "value is outside the unsigned integer range")
		}
		return nil
	}

	minimum, maximum := signedIntegerBounds(bits)
	if value < minimum || value > maximum {
		return newNumericRangeError(targetType, source, "value is outside the signed integer range")
	}
	return nil
}

func checkUnsignedIntegerToInteger(targetType reflect.Type, source reflect.Value, value uint64) error {
	bits := targetType.Bits()
	if targetType.Kind() >= reflect.Uint && targetType.Kind() <= reflect.Uintptr {
		if value > unsignedIntegerMaximum(bits) {
			return newNumericRangeError(targetType, source, "value is outside the unsigned integer range")
		}
		return nil
	}

	_, maximum := signedIntegerBounds(bits)
	if value > uint64(maximum) {
		return newNumericRangeError(targetType, source, "value is outside the signed integer range")
	}
	return nil
}

func signedIntegerBounds(bits int) (int64, int64) {
	switch bits {
	case 8:
		return math.MinInt8, math.MaxInt8
	case 16:
		return math.MinInt16, math.MaxInt16
	case 32:
		return math.MinInt32, math.MaxInt32
	default:
		return math.MinInt64, math.MaxInt64
	}
}

func unsignedIntegerMaximum(bits int) uint64 {
	if bits == 64 {
		return ^uint64(0)
	}
	return uint64(1)<<uint(bits) - 1
}
