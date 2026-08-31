package spotify

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// This intentionally supports only the observed, non-beatmatched None/Fade
// subset. It is not a generic protobuf injector or a DSP-curve generator.
// Field numbers/types come from Spotify's shipped 97355 protobuf module.
type nativeWireField struct {
	wire uint64
	n    uint64
	b    []byte
}

func nativeWireMessage(data []byte, allowed map[int]uint64) (map[int]nativeWireField, error) {
	if len(data) > 64<<10 {
		return nil, errors.New("recipe message exceeds 64 KiB")
	}
	fields := map[int]nativeWireField{}
	for len(data) > 0 {
		tag, n := binary.Uvarint(data)
		if n <= 0 {
			return nil, errors.New("invalid protobuf tag")
		}
		data = data[n:]
		field, wire := int(tag>>3), tag&7
		want, ok := allowed[field]
		if !ok || wire != want {
			return nil, fmt.Errorf("unsupported protobuf field or wire type: %d/%d", field, wire)
		}
		if _, ok := fields[field]; ok {
			return nil, errors.New("duplicate protobuf field")
		}
		v := nativeWireField{wire: wire}
		switch wire {
		case 0:
			v.n, n = binary.Uvarint(data)
			if n <= 0 {
				return nil, errors.New("invalid protobuf integer")
			}
			data = data[n:]
		case 1, 5:
			length := 8
			if wire == 5 {
				length = 4
			}
			if len(data) < length {
				return nil, errors.New("truncated fixed protobuf field")
			}
			v.b, data = data[:length], data[length:]
		case 2:
			length, n := binary.Uvarint(data)
			if n <= 0 || length > uint64(len(data)-n) {
				return nil, errors.New("invalid protobuf byte length")
			}
			data = data[n:]
			v.b, data = data[:int(length)], data[int(length):]
		}
		fields[field] = v
	}
	return fields, nil
}

func nativeFloatValue(v nativeWireField) float64 {
	if v.wire == 5 && len(v.b) == 4 {
		return float64(math.Float32frombits(binary.LittleEndian.Uint32(v.b)))
	}
	if v.wire == 1 && len(v.b) == 8 {
		return math.Float64frombits(binary.LittleEndian.Uint64(v.b))
	}
	return 0
}

func validateNativeRecipe(encoded string, from, to MixOccurrence) error {
	if len(encoded) == 0 || len(encoded) > 88<<10 {
		return errors.New("empty or oversized native recipe")
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || base64.StdEncoding.EncodeToString(data) != encoded {
		return errors.New("recipe must be canonical base64")
	}
	top, err := nativeWireMessage(data, map[int]uint64{1: 2, 2: 2, 3: 0, 4: 0, 5: 0})
	if err != nil {
		return err
	}
	if top[3].n > 1 || top[4].n != 1 || top[5].n != 0 {
		return errors.New("recipe must use native preset override and automatic beatmatch preference")
	}
	overlap, err := nativeWireMessage(top[1].b, map[int]uint64{1: 2, 2: 2, 3: 0, 4: 0, 5: 0, 6: 5, 7: 5, 8: 0, 9: 0, 10: 2, 11: 2, 12: 2, 13: 2, 14: 2, 15: 2, 16: 5, 17: 5, 18: 1, 19: 1})
	if err != nil {
		return err
	}
	preset, err := nativeWireMessage(top[2].b, map[int]uint64{1: 0, 2: 0})
	if err != nil {
		return fmt.Errorf("only native presets without style/curve overrides are supported: %w", err)
	}
	if preset[1].n > 1 || preset[2].n != 1 {
		return errors.New("only None (id0) and SimpleFade (id1), type FADE (1), are supported")
	}
	for _, bound := range []struct {
		field int
		value string
	}{{1, from.UID}, {2, to.UID}, {10, from.URI}, {11, to.URI}, {12, from.URI}, {13, to.URI}} {
		if string(overlap[bound.field].b) != bound.value {
			return fmt.Errorf("native recipe field %d does not bind the exact adjacent track occurrence", bound.field)
		}
	}
	for _, field := range []int{6, 7, 18, 19} {
		if nativeFloatValue(overlap[field]) != 1 {
			return errors.New("only finite unit-speed native recipes are supported")
		}
	}
	for _, field := range []int{16, 17} {
		bpm := nativeFloatValue(overlap[field])
		if math.IsNaN(bpm) || math.IsInf(bpm, 0) || bpm < 0 || bpm > 400 {
			return errors.New("native recipe BPM is non-finite or outside conservative bounds")
		}
	}
	if overlap[8].n != 0 || overlap[9].n != 0 {
		return errors.New("beatmatched/bar-based imports are not yet supported")
	}
	for _, field := range []int{3, 4, 5} {
		if overlap[field].n > math.MaxInt32 {
			return errors.New("invalid negative or oversized native millisecond value")
		}
	}
	a, b, duration := int64(overlap[3].n), int64(overlap[4].n), int64(overlap[5].n)
	if from.DurationMS <= 0 || to.DurationMS <= 0 || duration < 1 || duration > 35000 || a+duration > int64(from.DurationMS) || b+duration > int64(to.DurationMS) {
		return errors.New("native timing is unknown or outside track bounds")
	}
	if preset[1].n == 0 {
		if a != 0 || b != 0 || duration != 1 {
			return errors.New("None must use the native 1ms zero-cue sentinel")
		}
	} else if top[3].n != 1 || duration < 1000 || duration*5 > int64(from.DurationMS) || duration*5 > int64(to.DurationMS) {
		return errors.New("manual Fade needs overlap override and 1–35s within 20 percent of either track")
	}
	return nil
}

func nativeManualFadeRecipe(a, b MixOccurrence, startA, startB, duration int64) ([]byte, error) {
	if startA < 0 || startB < 0 || duration < 1000 || duration > 35000 {
		return nil, errors.New("manual Fade requires nonnegative explicit cues and duration 1–35s")
	}
	recipe := nativeTransitionRecipe(a, b, startA, startB, duration, 1, true)
	if err := validateNativeRecipe(b64(recipe), a, b); err != nil {
		return nil, err
	}
	return recipe, nil
}
