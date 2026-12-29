package report

import (
	"slices"
	"strings"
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

func (d Dimension) keyOf(in *call, modelName string) string {
	if d == DimModel {
		return modelName
	}
	return d.field(in)
}

func (d Dimension) field(in *call) string {
	t := in.turn
	switch d {
	case DimHour:
		return in.period(Hourly)
	case DimDay:
		return in.period(Daily)
	case DimWeek:
		return in.period(Weekly)
	case DimMonth:
		return in.period(Monthly)
	case DimAgent:
		return string(t.Agent)
	case DimProvider:
		return t.Provider
	case DimProject:
		return in.project
	case DimBranch:
		return t.Branch
	case DimSession:
		return t.SessionID
	}
	return ""
}
