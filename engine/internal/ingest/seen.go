package ingest

import (
	"cmp"
	"context"
	"hash/maphash"
	"math/bits"
	"slices"
	"strings"
	"time"

	"github.com/semyonfox/dagda/engine/internal/model"
)

// turnRef holds what putting calls in order needs from each, next to each
// other, because fetching it from the calls themselves is the slow part.
type turnRef struct {
	turn *model.Record
	sec  int64
	key  uint32 // hash of the call's key, or 0 for one without
	nsec int32
}

var keySeed = maphash.MakeSeed()

func refTo(t *model.Record) turnRef {
	ref := turnRef{turn: t, sec: t.Timestamp.Unix(), nsec: int32(t.Timestamp.Nanosecond())}
	if t.Key != "" {
		ref.key = max(uint32(maphash.String(keySeed, t.Key)), 1)
	}
	return ref
}

// seenTurns keeps the first call with each key. A map would do, but this is
// the one part of a scan that can't be shared between cores, and a slot only
// has to say where in kept to look.
type seenTurns struct {
	kept  []turnRef
	slots []uint32 // position in kept plus one, or 0 for a free slot
}

// newSeenTurns has room for n calls and adds them to kept.
func newSeenTurns(kept []turnRef, n int) *seenTurns {
	// at least half the slots stay free, so a search ends within a step or two
	return &seenTurns{kept: kept, slots: make([]uint32, 2<<bits.Len(uint(n)))}
}

// add returns the earlier call with the same key, or keeps this one.
func (s *seenTurns) add(ref turnRef) *turnRef {
	if ref.key != 0 {
		last := uint32(len(s.slots) - 1)
		at := ref.key & last
		for ; s.slots[at] != 0; at = (at + 1) & last {
			if first := &s.kept[s.slots[at]-1]; first.key == ref.key && first.turn.Key == ref.turn.Key {
				return first
			}
		}
		s.slots[at] = uint32(len(s.kept) + 1)
	}
	s.kept = append(s.kept, ref)
	return nil
}

func mergeRecord(kept *model.Record, t model.Turn) {
	// most repeats are content blocks carrying the same counts and rates
	if kept.Usage == t.Usage && kept.Model == t.Model && kept.ServiceTier == t.ServiceTier &&
		kept.InferenceGeo == t.InferenceGeo && kept.Credits == t.Credits && (t.Coverage == nil || kept.Coverage == t.Coverage) {
		kept.Copies += t.Copies + 1
		return
	}
	original := kept.Turn()
	mergeDuplicate(&original, &t)
	kept.Set(&original)
}

func mergeDuplicate(kept, t *model.Turn) {
	if kept.Coverage == nil {
		kept.Coverage = t.Coverage
	}
	kept.Copies += t.Copies + 1
	if t.Usage != kept.Usage && moreCompleteUsage(t.Usage, kept.Usage) {
		kept.Usage = t.Usage
		kept.UnpricedReason = t.UnpricedReason
		// The fuller snapshot is the one that knows the billing
		// tier. An empty tier must not wipe a tier already seen.
		if t.ServiceTier != "" {
			kept.ServiceTier = t.ServiceTier
		}
	} else if kept.ServiceTier == "" && t.ServiceTier != "" {
		kept.ServiceTier = t.ServiceTier
	}
	kept.InferenceGeo = cmp.Or(kept.InferenceGeo, t.InferenceGeo)
	// a snapshot that knows the call ran in fast mode wins,
	// whichever order the snapshots were written in
	if base, fast := strings.CutSuffix(t.Model, "-fast"); fast && base == kept.Model {
		kept.Model = t.Model
	}
	if t.Credits != nil && (kept.Credits == nil || *t.Credits > *kept.Credits) {
		kept.Credits = t.Credits
	}
}

// sortTurns orders calls by time, keeping the order of equal ones. Calls are
// first dealt into short spans of time, so only near neighbours are compared.
func (s *seenTurns) sortTurns() []*model.Record {
	refs := s.kept
	turns := make([]*model.Record, len(refs))
	if len(refs) == 0 {
		return turns
	}
	// calls with no date or a wrong one share the end spans, or a single one
	// would stretch the range until every other call fell into the same span
	oldest, newest := firstAgentLogs.Unix(), time.Now().Unix()
	near := func(r *turnRef) int64 { return min(max(r.sec, oldest), newest) }
	first, last := near(&refs[0]), near(&refs[0])
	for i := range refs {
		first, last = min(first, near(&refs[i])), max(last, near(&refs[i]))
	}
	spans := len(refs)/6 + 1
	shift := bits.Len64(uint64(last-first) / uint64(spans))
	starts := make([]int, spans+1)
	for i := range refs {
		starts[(near(&refs[i])-first)>>shift]++
	}
	for i := range spans {
		starts[i+1] += starts[i]
	}
	// the key index is no longer needed, so reuse it for the sort order
	dealt := s.slots[:len(refs)]
	// fill each span backwards, leaving starts at the first entry
	for i := len(refs) - 1; i >= 0; i-- {
		span := (near(&refs[i]) - first) >> shift
		starts[span]--
		dealt[starts[span]] = uint32(i)
	}
	const batch = 64
	eachFile(context.Background(), (spans+batch-1)/batch, func(n int) {
		for span := n * batch; span < min((n+1)*batch, spans); span++ {
			from, to := starts[span], starts[span+1]
			slices.SortFunc(dealt[from:to], func(i, j uint32) int {
				a, b := &refs[i], &refs[j]
				if a.sec != b.sec {
					return cmp.Compare(a.sec, b.sec)
				}
				if a.nsec != b.nsec {
					return cmp.Compare(a.nsec, b.nsec)
				}
				return cmp.Compare(i, j)
			})
			for i := from; i < to; i++ {
				turns[i] = refs[dealt[i]].turn
			}
		}
	})
	return turns
}

func moreCompleteUsage(a, b model.Usage) bool {
	if left, right := a.Total(), b.Total(); left != right {
		return left > right
	}
	if a.CacheWrite1h != b.CacheWrite1h {
		return a.CacheWrite1h > b.CacheWrite1h
	}
	if a.Reasoning != b.Reasoning {
		return a.Reasoning > b.Reasoning
	}
	return a.ContextTokens > b.ContextTokens
}
