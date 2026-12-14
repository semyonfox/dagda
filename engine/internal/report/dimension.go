package report

import (
	"slices"
	"strings"

	"github.com/semyonfox/dagda/engine/internal/cost"
	"github.com/semyonfox/dagda/engine/internal/model"
)

type Dimension string

const (
	DimHour     Dimension = "hour"
	DimDay      Dimension = "day"
	DimWeek     Dimension = "week"
	DimMonth    Dimension = "month"
	DimAgent    Dimension = "agent"
	DimModel    Dimension = "model"
	DimProvider Dimension = "provider"
	DimProject  Dimension = "project"
	DimBranch   Dimension = "branch"
	DimSession  Dimension = "session"
)

var Dimensions = []Dimension{
	DimHour, DimDay, DimWeek, DimMonth, DimAgent, DimModel, DimProvider, DimProject, DimBranch, DimSession,
}

func ParseDimensions(spec string) ([]Dimension, error) {
	if strings.TrimSpace(spec) == "" {
		return nil, nil
	}
	var out []Dimension
	for _, part := range strings.Split(spec, ",") {
		p := Dimension(strings.ToLower(strings.TrimSpace(part)))
		if p == "" {
			continue
		}
		// An explicit opt-out of nesting, so the flat table stays reachable now
		// that grouping is the default.
		if p == "none" || p == "flat" {
			return nil, nil
		}
		if !p.valid() {
			return nil, &UnknownDimensionError{Name: string(p)}
		}
		out = append(out, p)
	}
	return out, nil
}

type UnknownDimensionError struct{ Name string }

func (e *UnknownDimensionError) Error() string {
	names := make([]string, len(Dimensions))
	for i, d := range Dimensions {
		names[i] = string(d)
	}
	return "unknown grouping " + e.Name + " (valid: " + strings.Join(names, ", ") + ")"
}

func (d Dimension) valid() bool { return slices.Contains(Dimensions, d) }

func (d Dimension) Title() string { return strings.ToUpper(string(d)) }

func (d Dimension) keyOf(t model.Turn, c cost.Cost) string {
	switch d {
	case DimHour:
		return bucketKey(t.Timestamp, Hourly)
	case DimDay:
		return bucketKey(t.Timestamp, Daily)
	case DimWeek:
		return bucketKey(t.Timestamp, Weekly)
	case DimMonth:
		return bucketKey(t.Timestamp, Monthly)
	case DimAgent:
		return string(t.Agent)
	case DimModel:
		if c.Model != "" {
			return c.Model
		}
		return t.Model
	case DimProvider:
		return t.Provider
	case DimProject:
		return t.Project
	case DimBranch:
		return t.Branch
	case DimSession:
		return t.SessionID
	}
	return ""
}
