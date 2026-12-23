package ingest

import (
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/semyonfox/dagda/engine/internal/model"
)

func parseAntigravityGeneration(data []byte) (antigravityModel, uint64, time.Time, string, []antigravityUsage, bool) {
	outer, ok := parseAntigravityProtoOnly(data, 1, 4)
	if !ok {
		return antigravityModel{}, 0, time.Time{}, "", nil, false
	}
	chatModelData, ok := antigravityProtoBytes(outer, 1)
	if !ok {
		return antigravityModel{}, 0, time.Time{}, "", nil, false
	}
	chatModel, ok := parseAntigravityProtoOnly(chatModelData, 3, 4, 9, 19)
	if !ok {
		return antigravityModel{}, 0, time.Time{}, "", nil, false
	}

	// response_model is the only descriptor-backed text model field. Do not
	// promote unknown protobuf fields into a priceable model name.
	modelName := antigravityProtoText(chatModel, 19, antigravityMaxModelBytes)
	model := antigravityModelFromText(modelName)
	modelID := antigravityModelID(chatModel, 3)
	timestamp, _ := antigravityGenerationTimestamp(chatModel)
	executionID := antigravityProtoText(outer, 4, antigravityMaxIDBytes)
	var usages []antigravityUsage
	if usageData, found := antigravityProtoBytes(chatModel, 4); found {
		if usage, valid := parseAntigravityUsage(usageData); valid {
			usages = append(usages, usage)
		}
	}
	return model, modelID, timestamp, executionID, usages, true
}

func parseAntigravityStepTimestamp(data []byte) (antigravityStepTimeMetadata, bool) {
	fields, ok := parseAntigravityProtoOnly(data, 1, 8, 9, 12)
	if !ok {
		return antigravityStepTimeMetadata{}, false
	}
	timestamp, ok := antigravityStepTimestamp(fields)
	if !ok {
		return antigravityStepTimeMetadata{}, false
	}

	var responseID string
	if chatModelData, found := antigravityProtoBytes(fields, 9); found {
		if chatModel, valid := parseAntigravityProtoOnly(chatModelData, 11); valid {
			responseID = antigravityProtoText(chatModel, 11, antigravityMaxIDBytes)
		}
	}
	executionID := antigravityProtoText(fields, 12, antigravityMaxIDBytes)
	if responseID == "" && executionID == "" {
		return antigravityStepTimeMetadata{}, false
	}
	return antigravityStepTimeMetadata{
		timestamp: timestamp, responseID: responseID, executionID: executionID,
	}, true
}

func parseAntigravityUsage(data []byte) (antigravityUsage, bool) {
	fields, ok := parseAntigravityProtoOnly(data, 1, 2, 3, 4, 5, 11)
	if !ok {
		return antigravityUsage{}, false
	}
	input, ok := antigravityTokenCount(fields, 2)
	if !ok {
		return antigravityUsage{}, false
	}
	totalOutput, ok := antigravityTokenCount(fields, 3)
	if !ok {
		return antigravityUsage{}, false
	}
	cacheWrite, ok := antigravityTokenCount(fields, 4)
	if !ok {
		return antigravityUsage{}, false
	}
	cacheRead, ok := antigravityTokenCount(fields, 5)
	if !ok {
		return antigravityUsage{}, false
	}

	usage, valid := (model.Usage{
		Input: input, Output: totalOutput, CacheWrite: cacheWrite, CacheRead: cacheRead,
	}).Sanitize()
	if !valid || usage.IsZero() {
		return antigravityUsage{}, false
	}
	usage.ContextTokens = usage.PromptTokens()

	modelID, _, ok := antigravityProtoVarint(fields, 1)
	if !ok {
		return antigravityUsage{}, false
	}
	return antigravityUsage{
		usage: usage, modelID: modelID,
		responseID: antigravityProtoText(fields, 11, antigravityMaxIDBytes),
	}, true
}

func antigravityGenerationTimestamp(fields []antigravityProtoField) (time.Time, bool) {
	wrapperData, ok := antigravityProtoBytes(fields, 9)
	if !ok {
		return time.Time{}, false
	}
	wrapper, ok := parseAntigravityProtoOnly(wrapperData, 4)
	if !ok {
		return time.Time{}, false
	}
	timestampData, ok := antigravityProtoBytes(wrapper, 4)
	if !ok {
		return time.Time{}, false
	}
	return antigravityTimestamp(timestampData)
}

func antigravityStepTimestamp(fields []antigravityProtoField) (time.Time, bool) {
	for _, number := range [...]protowire.Number{8, 1} {
		if data, ok := antigravityProtoBytes(fields, number); ok {
			if timestamp, ok := antigravityTimestamp(data); ok {
				return timestamp, true
			}
		}
	}
	return time.Time{}, false
}

func antigravityTimestamp(data []byte) (time.Time, bool) {
	fields, ok := parseAntigravityProtoOnly(data, 1, 2)
	if !ok {
		return time.Time{}, false
	}
	seconds, found, ok := antigravityProtoVarint(fields, 1)
	// google.protobuf.Timestamp is defined through 9999-12-31T23:59:59Z.
	if !ok || !found || seconds == 0 || seconds > 253_402_300_799 {
		return time.Time{}, false
	}
	nanos, found, ok := antigravityProtoVarint(fields, 2)
	if !ok || (found && nanos >= uint64(time.Second)) {
		return time.Time{}, false
	}
	return time.Unix(int64(seconds), int64(nanos)), true
}

func antigravityTokenCount(fields []antigravityProtoField, number protowire.Number) (int64, bool) {
	value, found, ok := antigravityProtoVarint(fields, number)
	if !ok {
		return 0, false
	}
	if !found {
		return 0, true
	}
	if value > math.MaxInt64 {
		return 0, false
	}
	return int64(value), true
}

func antigravityModelID(fields []antigravityProtoField, number protowire.Number) uint64 {
	value, found, ok := antigravityProtoVarint(fields, number)
	if !ok || !found {
		return 0
	}
	return value
}

type antigravityProtoField struct {
	number protowire.Number
	wire   protowire.Type
	varint uint64
	bytes  []byte
}

func parseAntigravityProtoOnly(data []byte, keep ...protowire.Number) ([]antigravityProtoField, bool) {
	fields := make([]antigravityProtoField, 0, 8)
	for fieldCount := 0; len(data) > 0; fieldCount++ {
		if fieldCount == antigravityMaxProtoFields {
			return nil, false
		}
		number, wire, tagLen := protowire.ConsumeTag(data)
		if tagLen < 0 || !number.IsValid() {
			return nil, false
		}
		data = data[tagLen:]
		field := antigravityProtoField{number: number, wire: wire}
		var valueLen int
		switch wire {
		case protowire.VarintType:
			field.varint, valueLen = protowire.ConsumeVarint(data)
		case protowire.BytesType:
			field.bytes, valueLen = protowire.ConsumeBytes(data)
		case protowire.Fixed32Type, protowire.Fixed64Type:
			valueLen = protowire.ConsumeFieldValue(number, wire, data)
		default:
			return nil, false
		}
		if valueLen < 0 {
			return nil, false
		}
		data = data[valueLen:]
		if slices.Contains(keep, number) {
			fields = append(fields, field)
		}
	}
	return fields, true
}

func antigravityProtoBytes(fields []antigravityProtoField, number protowire.Number) ([]byte, bool) {
	var value []byte
	found := false
	for _, field := range fields {
		if field.number != number {
			continue
		}
		if field.wire != protowire.BytesType {
			return nil, false
		}
		value = field.bytes
		found = true
	}
	return value, found
}

func antigravityProtoVarint(fields []antigravityProtoField, number protowire.Number) (uint64, bool, bool) {
	var value uint64
	found := false
	for _, field := range fields {
		if field.number != number {
			continue
		}
		if field.wire != protowire.VarintType {
			return 0, false, false
		}
		value = field.varint
		found = true
	}
	return value, found, true
}

func antigravityProtoText(fields []antigravityProtoField, number protowire.Number, limit int) string {
	value, ok := antigravityProtoBytes(fields, number)
	if !ok || len(value) == 0 || len(value) > limit || !utf8.Valid(value) {
		return ""
	}
	return strings.TrimSpace(string(value))
}
