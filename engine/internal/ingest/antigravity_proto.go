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

type antigravityMetadata struct {
	model       antigravityModel
	modelID     uint64
	timestamp   time.Time
	executionID string
	primary     antigravityUsage
	retries     []antigravityUsage
}

func parseAntigravityGeneration(data []byte) (antigravityMetadata, bool) {
	outer, ok := new(antigravityFields).read(data, 1, 4)
	if !ok {
		return antigravityMetadata{}, false
	}
	chatData, ok := antigravityProtoBytes(outer, 1)
	if !ok {
		return antigravityMetadata{}, false
	}
	chat, ok := new(antigravityFields).read(chatData, 3, 4, 9, 17, 19, 21, 22)
	if !ok {
		return antigravityMetadata{}, false
	}

	modelName := antigravityProtoText(chat, 19, antigravityMaxModelBytes)
	if modelName == "" {
		modelName = antigravityProtoText(chat, 22, antigravityMaxModelBytes)
	}
	if modelName == "" {
		modelName = antigravityProtoText(chat, 21, antigravityMaxModelBytes)
	}
	m := antigravityMetadata{
		model:       antigravityModelFromText(modelName),
		modelID:     antigravityModelID(chat, 3),
		executionID: antigravityProtoText(outer, 4, antigravityMaxIDBytes),
	}
	m.timestamp, _ = antigravityGenerationTimestamp(chat)
	m.readUsage(chat, 4, 17)
	return m, true
}

func parseAntigravityStep(data []byte) (antigravityMetadata, bool) {
	fields, ok := new(antigravityFields).read(data, 1, 8, 9, 11, 12, 24, 28)
	if !ok {
		return antigravityMetadata{}, false
	}
	var m antigravityMetadata
	m.timestamp, _ = antigravityStepTimestamp(fields)
	m.executionID = antigravityProtoText(fields, 12, antigravityMaxIDBytes)
	if info, found := antigravityProtoBytes(fields, 24); found {
		modelFields, _ := new(antigravityFields).read(info, 1, 8, 12)
		name := antigravityProtoText(modelFields, 12, antigravityMaxModelBytes)
		if name == "" {
			name = antigravityProtoText(modelFields, 8, antigravityMaxModelBytes)
		}
		m.model = antigravityModelFromText(name)
		m.modelID = antigravityModelID(modelFields, 1)
	}
	if m.modelID == 0 {
		m.modelID = antigravityModelID(fields, 11)
	}
	m.readUsage(fields, 9, 28)
	return m, true
}

func (m *antigravityMetadata) readUsage(fields []antigravityProtoField, primary, retries protowire.Number) {
	if raw, ok := antigravityProtoBytes(fields, primary); ok {
		m.primary, _ = parseAntigravityUsage(raw)
		if m.modelID == 0 {
			m.modelID = m.primary.modelID
		}
	}
	// both CortexStepMetadata and ChatModelMetadata repeat RetryInfo.usage
	for _, field := range fields {
		if field.number != retries || field.wire != protowire.BytesType {
			continue
		}
		retry, ok := new(antigravityFields).read(field.bytes, 2)
		if !ok {
			continue
		}
		raw, ok := antigravityProtoBytes(retry, 2)
		if !ok {
			continue
		}
		usage, ok := parseAntigravityUsage(raw)
		if ok && usage != m.primary {
			m.retries = append(m.retries, usage)
		}
	}
}

func parseAntigravityUsage(data []byte) (antigravityUsage, bool) {
	fields, ok := new(antigravityFields).read(data, 1, 2, 3, 4, 5, 7, 9, 10, 11, 12)
	if !ok {
		return antigravityUsage{}, false
	}
	record := antigravityUsage{
		responseID: antigravityProtoText(fields, 11, antigravityMaxIDBytes),
		messageID:  antigravityProtoText(fields, 7, antigravityMaxIDBytes),
		providerID: antigravityProtoText(fields, 12, antigravityMaxIDBytes),
	}
	input, ok := antigravityTokenCount(fields, 2)
	if !ok {
		return record, false
	}
	totalOutput, ok := antigravityTokenCount(fields, 3)
	if !ok {
		return record, false
	}
	cacheWrite, ok := antigravityTokenCount(fields, 4)
	if !ok {
		return record, false
	}
	cacheRead, ok := antigravityTokenCount(fields, 5)
	if !ok {
		return record, false
	}

	thinking, _ := antigravityTokenCount(fields, 9)
	response, _ := antigravityTokenCount(fields, 10)
	// the split is a fallback for older records without a total, never an extra charge
	if totalOutput == 0 {
		totalOutput = model.AddTokens(thinking, response)
	}
	if model.AddTokens(thinking, response) > totalOutput {
		thinking = 0
	}
	usage, valid := (model.Usage{
		Input: input, Output: totalOutput, Reasoning: thinking, CacheWrite: cacheWrite, CacheRead: cacheRead,
	}).Sanitize()
	if !valid || usage.IsZero() {
		return record, false
	}
	usage.ContextTokens = usage.PromptTokens()

	modelID, _, ok := antigravityProtoVarint(fields, 1)
	if !ok {
		return record, false
	}
	record.usage, record.modelID = usage, modelID
	return record, true
}

func antigravityGenerationTimestamp(fields []antigravityProtoField) (time.Time, bool) {
	wrapperData, ok := antigravityProtoBytes(fields, 9)
	if !ok {
		return time.Time{}, false
	}
	wrapper, ok := new(antigravityFields).read(wrapperData, 4)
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
	fields, ok := new(antigravityFields).read(data, 1, 2)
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

// keep the usual scalar fields on the stack. Only repeated fields need more space
type antigravityFields [11]antigravityProtoField

func (buf *antigravityFields) read(data []byte, keep ...protowire.Number) ([]antigravityProtoField, bool) {
	fields := buf[:0]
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
