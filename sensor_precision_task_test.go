package copier_test

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jinzhu/copier"
)

type taskSensorReading struct {
	Value float64
}

type taskSensorReplayFloat32 struct {
	Value float32
}

type taskSensorReplayFloat64 struct {
	Value float64
}

type taskSensorIntegerReading struct {
	Value int64
}

func taskTinySignal() float64 {
	return 1e-6 * 1e-6
}

func TestTaskSensorTinySignalKeepsMagnitude(t *testing.T) {
	t.Parallel()

	tiny := taskTinySignal()
	source := []taskSensorReading{
		{Value: tiny},
		{Value: -tiny},
		{Value: tiny * 1.25},
		{Value: tiny * 0.5},
	}

	var replay []taskSensorReplayFloat32
	if err := copier.Copy(&replay, &source); err != nil {
		t.Fatalf("copy tiny float64 readings to float32 failed: %v", err)
	}
	if len(replay) != len(source) {
		t.Fatalf("replay length = %d, want %d", len(replay), len(source))
	}

	for index, reading := range source {
		got := replay[index].Value
		want := float32(reading.Value)
		if got == 0 {
			t.Fatalf("reading %d collapsed to zero: source=%v", index, reading.Value)
		}
		if got != want {
			t.Fatalf("reading %d = %v (%08x), want %v (%08x)",
				index, got, math.Float32bits(got), want, math.Float32bits(want))
		}
		if math.Abs(float64(got)) < math.Abs(reading.Value)*0.5 {
			t.Fatalf("reading %d lost magnitude: source=%v got=%v", index, reading.Value, got)
		}
	}

	var single taskSensorReplayFloat32
	if err := copier.Copy(&single, &taskSensorReading{Value: tiny}); err != nil {
		t.Fatalf("copy single tiny reading failed: %v", err)
	}
	if single.Value != float32(tiny) || single.Value == 0 {
		t.Fatalf("single tiny reading = %v, want %v", single.Value, float32(tiny))
	}

	directSource := []float64{tiny, -tiny, tiny * 1.25, tiny * 0.5}
	directReplay := make([]float32, len(directSource))
	if err := copier.Copy(&directReplay, &directSource); err != nil {
		t.Fatalf("copy direct float64 slice to float32 failed: %v", err)
	}
	for index, value := range directSource {
		if directReplay[index] == 0 || directReplay[index] != float32(value) {
			t.Fatalf("direct slice reading %d = %v, want %v", index, directReplay[index], float32(value))
		}
	}

	preciseSource := []taskSensorReading{
		{Value: tiny},
		{Value: 1e-300},
		{Value: math.SmallestNonzeroFloat64},
	}
	var preciseReplay []taskSensorReplayFloat64
	if err := copier.Copy(&preciseReplay, &preciseSource); err != nil {
		t.Fatalf("copy float64 readings to float64 failed: %v", err)
	}
	for index, reading := range preciseSource {
		if preciseReplay[index].Value != reading.Value {
			t.Fatalf("float64 reading %d changed: got=%v want=%v",
				index, preciseReplay[index].Value, reading.Value)
		}
	}

	const signalCount = 16
	signals := make([]taskSensorReading, signalCount)
	var sourceSum float64
	for index := range signals {
		signals[index].Value = tiny
		sourceSum += signals[index].Value
	}

	var combined []taskSensorReplayFloat32
	if err := copier.Copy(&combined, &signals); err != nil {
		t.Fatalf("copy combined weak signals failed: %v", err)
	}
	var replaySum float64
	for _, reading := range combined {
		if reading.Value == 0 {
			t.Fatal("a weak combined signal was copied as zero")
		}
		replaySum += float64(reading.Value)
	}
	if replaySum == 0 || math.Abs(replaySum-sourceSum)/sourceSum > 1e-5 {
		t.Fatalf("combined weak signal sum = %v, want approximately %v", replaySum, sourceSum)
	}
}

func TestTaskSensorUnstorableValuesReportRange(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		src  interface{}
		dst  interface{}
	}{
		{
			name: "float64 underflow to float32",
			src:  &[]taskSensorReading{{Value: 1e-300}},
			dst:  &[]taskSensorReplayFloat32{},
		},
		{
			name: "float64 overflow to float32",
			src:  &[]taskSensorReading{{Value: 1e300}},
			dst:  &[]taskSensorReplayFloat32{},
		},
		{
			name: "sub-unit float collapses to int64",
			src:  &[]taskSensorReading{{Value: taskTinySignal()}},
			dst:  &[]taskSensorIntegerReading{},
		},
		{
			name: "float overflow to int64",
			src:  &[]taskSensorReading{{Value: 1e100}},
			dst:  &[]taskSensorIntegerReading{},
		},
		{
			name: "int64 narrowing to int32",
			src:  &[]struct{ Value int64 }{{Value: 1 << 40}},
			dst:  &[]struct{ Value int32 }{},
		},
		{
			name: "negative int64 to uint32",
			src:  &[]struct{ Value int64 }{{Value: -1}},
			dst:  &[]struct{ Value uint32 }{},
		},
		{
			name: "uint64 narrowing to int32",
			src:  &[]struct{ Value uint64 }{{Value: 1 << 40}},
			dst:  &[]struct{ Value int32 }{},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := copier.Copy(tc.dst, tc.src)
			if !errors.Is(err, copier.ErrNumericRange) {
				t.Fatalf("expected copier.ErrNumericRange, got %v", err)
			}
			if !strings.Contains(err.Error(), "out of range") {
				t.Fatalf("range error does not identify the range failure: %v", err)
			}
		})
	}

	var tinyFloat float64 = 1e-300
	var narrowFloat float32
	if err := copier.Copy(&narrowFloat, &tinyFloat); !errors.Is(err, copier.ErrNumericRange) {
		t.Fatalf("direct numeric copy expected ErrNumericRange, got %v", err)
	}
	if narrowFloat != 0 {
		t.Fatalf("destination changed after failed range copy: %v", narrowFloat)
	}
}

func TestTaskSensorNormalReadingsRemainBitCompatible(t *testing.T) {
	t.Parallel()

	type sameSource struct {
		Int8Value    int8
		Int16Value   int16
		Int32Value   int32
		Int64Value   int64
		Uint8Value   uint8
		Uint16Value  uint16
		Uint32Value  uint32
		Uint64Value  uint64
		Float32Value float32
		Float64Value float64
	}

	same := sameSource{
		Int8Value:    -8,
		Int16Value:   -1234,
		Int32Value:   -123456,
		Int64Value:   -1234567890123,
		Uint8Value:   255,
		Uint16Value:  65535,
		Uint32Value:  4294967295,
		Uint64Value:  1234567890123456,
		Float32Value: 1.25,
		Float64Value: 123.456789012345,
	}
	var sameTarget sameSource
	if err := copier.Copy(&sameTarget, &same); err != nil {
		t.Fatalf("same-type normal copy failed: %v", err)
	}
	if sameTarget != same {
		t.Fatalf("same-type normal copy changed values:\ngot  %#v\nwant %#v", sameTarget, same)
	}

	type widenedSource struct {
		IntValue     int32
		UintValue    uint8
		Float32Value float32
		Float64Value float64
	}
	type widenedTarget struct {
		IntValue     int64
		UintValue    uint16
		Float32Value float64
		Float64Value float32
	}

	widenedSourceValue := widenedSource{
		IntValue:     -123456,
		UintValue:    255,
		Float32Value: float32(1.25),
		Float64Value: 5.5,
	}
	var widenedTargetValue widenedTarget
	if err := copier.Copy(&widenedTargetValue, &widenedSourceValue); err != nil {
		t.Fatalf("safe widening copy failed: %v", err)
	}
	if widenedTargetValue.IntValue != int64(widenedSourceValue.IntValue) {
		t.Errorf("IntValue = %d, want %d", widenedTargetValue.IntValue, int64(widenedSourceValue.IntValue))
	}
	if widenedTargetValue.UintValue != uint16(widenedSourceValue.UintValue) {
		t.Errorf("UintValue = %d, want %d", widenedTargetValue.UintValue, uint16(widenedSourceValue.UintValue))
	}
	if widenedTargetValue.Float32Value != float64(widenedSourceValue.Float32Value) {
		t.Errorf("Float32Value widening changed: got %v want %v",
			widenedTargetValue.Float32Value, float64(widenedSourceValue.Float32Value))
	}
	wantNarrowFloatBits := math.Float32bits(float32(widenedSourceValue.Float64Value))
	if math.Float32bits(widenedTargetValue.Float64Value) != wantNarrowFloatBits {
		t.Errorf("Float64Value narrowing bits = %08x, want %08x",
			math.Float32bits(widenedTargetValue.Float64Value), wantNarrowFloatBits)
	}

	normalFloats := []float64{
		0,
		-0,
		1,
		-1,
		0.5,
		1.25,
		3.141592653589793,
		123456.789,
		1_000_000,
		1e20,
		1e30,
	}
	for _, value := range normalFloats {
		var source float64 = value
		var target float32
		if err := copier.Copy(&target, &source); err != nil {
			t.Errorf("normal float %v copy failed: %v", value, err)
			continue
		}
		if math.Float32bits(target) != math.Float32bits(float32(value)) {
			t.Errorf("normal float %v changed bits: got %08x want %08x",
				value, math.Float32bits(target), math.Float32bits(float32(value)))
		}
	}
}

func TestTaskSensorBatchTwoMillionNoSilentZero(t *testing.T) {
	const readingCount = 2_000_000

	source := make([]taskSensorReading, readingCount)
	for index := range source {
		switch index % 8 {
		case 0:
			source[index].Value = taskTinySignal()
		case 1:
			source[index].Value = -taskTinySignal()
		case 2:
			source[index].Value = 1.23456789e-12
		case 3:
			source[index].Value = -1.23456789e-12
		case 4:
			source[index].Value = 5.00000001e-13
		case 5:
			source[index].Value = 9.99999999e-13
		case 6:
			source[index].Value = 1e-12 * float64(1+(index%1000)) / 1000
		default:
			source[index].Value = -1e-12 * float64(1+(index%1000)) / 1000
		}
	}

	replay := make([]taskSensorReplayFloat32, readingCount)
	start := time.Now()
	if err := copier.Copy(&replay, &source); err != nil {
		t.Fatalf("two-million reading batch failed: %v", err)
	}
	elapsed := time.Since(start)

	zeroCollapses := 0
	for index := range source {
		if source[index].Value != 0 && replay[index].Value == 0 {
			zeroCollapses++
			if zeroCollapses <= 10 {
				t.Errorf("reading %d collapsed to zero: source=%v", index, source[index].Value)
			}
		}
		if replay[index].Value != float32(source[index].Value) {
			t.Fatalf("reading %d replay mismatch: got %v want %v",
				index, replay[index].Value, float32(source[index].Value))
		}
	}
	if zeroCollapses != 0 {
		t.Fatalf("found %d silent zero collapses", zeroCollapses)
	}

	rate := float64(readingCount) / elapsed.Seconds()
	t.Logf("batch=%d elapsed=%s rate=%.0f readings/s zero_collapses=0", readingCount, elapsed, rate)
	if elapsed > 30*time.Second {
		t.Fatalf("two-million batch took %s, indicating a severe performance regression", elapsed)
	}
}

func BenchmarkTaskSensorBatchTwoMillion(b *testing.B) {
	const readingCount = 2_000_000

	source := make([]taskSensorReading, readingCount)
	for index := range source {
		source[index].Value = taskTinySignal() * (1 + float64(index%1000)*1e-6)
	}
	replay := make([]taskSensorReplayFloat32, readingCount)

	b.ReportAllocs()
	b.ResetTimer()
	start := time.Now()
	for iteration := 0; iteration < b.N; iteration++ {
		if err := copier.Copy(&replay, &source); err != nil {
			b.Fatal(err)
		}
	}
	elapsed := time.Since(start)
	b.StopTimer()

	b.ReportMetric(float64(readingCount*b.N)/elapsed.Seconds(), "readings/s")
}
