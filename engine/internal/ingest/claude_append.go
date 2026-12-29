package ingest

import (
	"os"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// split replies can change both the winning usage and the command directory
func disjointCalls(a, b []model.Record) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	keys := make(map[string]bool, len(a))
	for i := range a {
		if k := a[i].Key; k != "" {
			keys[claudeCall(k)] = true
		}
	}
	for i := range b {
		if keys[claudeCall(b[i].Key)] {
			return false
		}
	}
	return true
}

func (c *Claude) growingLog(log *cachedLog, f *os.File, old logPrefix) ([]model.Record, error) {

	r := &transcript{f: f}
	if old.check != "" {
		if r.matches(&old) {
			tail, safe := c.readPart(r, log.path)
			if safe {
				before := old.calls.turnsExtra(len(tail))
				if old.calls.err == nil && old.calls.buf == "" && disjointCalls(before, tail) {
					log.check = r.checksum()
					return append(before, tail...), r.err
				}
			}
		}
		if err := r.restart(); err != nil {
			return nil, err
		}
	}
	turns, safe := c.readPart(r, log.path)
	if safe {
		log.check = r.checksum()
	}
	return turns, r.err
}
