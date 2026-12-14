package pricing

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
)

// Compact binary cache for decoded pricing datasets; invalidated by sourceFilesCRC.

const (
	pricingCacheMagic   = "DAGDATB1"
	pricingCacheTrailer = "end"
)

var errPricingCodec = errors.New("damaged pricing table cache")

const (
	rateHasIn uint16 = 1 << iota
	rateHasOut
	rateHasCacheRead
	rateHasCacheWrite
	rateHasCacheWrite1h
	rateHasTierThreshold
	rateHasTierIn
	rateHasTierOut
	rateHasTierCacheRead
	rateHasTierCacheWrite
	rateHasSource
	rateHasSchedule
	rateHasOffPeak
	rateHasPriority
	rateHasUltrafast
)

const (
	modelFlagFirstParty uint8 = 1 << iota
	modelFlagIDSameAsKey
	modelFlagNilModel
)

type pricingEncoder struct {
	buf     []byte
	interns map[string]uint64
}

func (e *pricingEncoder) uint(v uint64) { e.buf = binary.AppendUvarint(e.buf, v) }
func (e *pricingEncoder) int(v int64)   { e.buf = binary.AppendVarint(e.buf, v) }

func (e *pricingEncoder) float(v float64) {
	e.buf = binary.LittleEndian.AppendUint64(e.buf, math.Float64bits(v))
}

func (e *pricingEncoder) str(s string) {
	e.uint(uint64(len(s)))
	e.buf = append(e.buf, s...)
}

func (e *pricingEncoder) intern(s string) {
	if i, ok := e.interns[s]; ok {
		e.uint(i)
		return
	}
	i := uint64(len(e.interns))
	e.interns[s] = i
	e.uint(i)
	e.str(s)
}

func (e *pricingEncoder) date(d Date) {
	e.int(int64(d.Y))
	e.int(int64(d.M))
	e.int(int64(d.D))
}

func (e *pricingEncoder) speedRate(s *SpeedRate) {
	var mask uint8
	if s.In != 0 {
		mask |= 1 << 0
	}
	if s.Out != 0 {
		mask |= 1 << 1
	}
	if s.CacheRead != 0 {
		mask |= 1 << 2
	}
	if s.CacheWrite != 0 {
		mask |= 1 << 3
	}
	if s.TierIn != 0 {
		mask |= 1 << 4
	}
	if s.TierOut != 0 {
		mask |= 1 << 5
	}
	if s.TierCacheRead != 0 {
		mask |= 1 << 6
	}
	if s.TierCacheWrite != 0 {
		mask |= 1 << 7
	}
	e.buf = append(e.buf, mask)
	if mask&(1<<0) != 0 {
		e.float(s.In)
	}
	if mask&(1<<1) != 0 {
		e.float(s.Out)
	}
	if mask&(1<<2) != 0 {
		e.float(s.CacheRead)
	}
	if mask&(1<<3) != 0 {
		e.float(s.CacheWrite)
	}
	if mask&(1<<4) != 0 {
		e.float(s.TierIn)
	}
	if mask&(1<<5) != 0 {
		e.float(s.TierOut)
	}
	if mask&(1<<6) != 0 {
		e.float(s.TierCacheRead)
	}
	if mask&(1<<7) != 0 {
		e.float(s.TierCacheWrite)
	}
}

func (e *pricingEncoder) rate(r *Rate) {
	var mask uint16
	if r.In != 0 {
		mask |= rateHasIn
	}
	if r.Out != 0 {
		mask |= rateHasOut
	}
	if r.CacheRead != 0 {
		mask |= rateHasCacheRead
	}
	if r.CacheWrite != 0 {
		mask |= rateHasCacheWrite
	}
	if r.CacheWrite1h != 0 {
		mask |= rateHasCacheWrite1h
	}
	if r.TierThreshold != 0 {
		mask |= rateHasTierThreshold
	}
	if r.TierIn != 0 {
		mask |= rateHasTierIn
	}
	if r.TierOut != 0 {
		mask |= rateHasTierOut
	}
	if r.TierCacheRead != 0 {
		mask |= rateHasTierCacheRead
	}
	if r.TierCacheWrite != 0 {
		mask |= rateHasTierCacheWrite
	}
	if r.Source != "" {
		mask |= rateHasSource
	}
	if r.Schedule != "" {
		mask |= rateHasSchedule
	}
	if r.OffPeak != nil {
		mask |= rateHasOffPeak
	}
	if r.Priority != nil {
		mask |= rateHasPriority
	}
	if r.Ultrafast != nil {
		mask |= rateHasUltrafast
	}
	e.uint(uint64(mask))
	e.date(r.From)
	if mask&rateHasIn != 0 {
		e.float(r.In)
	}
	if mask&rateHasOut != 0 {
		e.float(r.Out)
	}
	if mask&rateHasCacheRead != 0 {
		e.float(r.CacheRead)
	}
	if mask&rateHasCacheWrite != 0 {
		e.float(r.CacheWrite)
	}
	if mask&rateHasCacheWrite1h != 0 {
		e.float(r.CacheWrite1h)
	}
	if mask&rateHasTierThreshold != 0 {
		e.int(r.TierThreshold)
	}
	if mask&rateHasTierIn != 0 {
		e.float(r.TierIn)
	}
	if mask&rateHasTierOut != 0 {
		e.float(r.TierOut)
	}
	if mask&rateHasTierCacheRead != 0 {
		e.float(r.TierCacheRead)
	}
	if mask&rateHasTierCacheWrite != 0 {
		e.float(r.TierCacheWrite)
	}
	if mask&rateHasSource != 0 {
		e.intern(r.Source)
	}
	if mask&rateHasSchedule != 0 {
		e.intern(r.Schedule)
	}
	if mask&rateHasOffPeak != 0 {
		e.float(r.OffPeak.In)
		e.float(r.OffPeak.Out)
		e.float(r.OffPeak.CacheRead)
		e.float(r.OffPeak.CacheWrite)
	}
	if mask&rateHasPriority != 0 {
		e.speedRate(r.Priority)
	}
	if mask&rateHasUltrafast != 0 {
		e.speedRate(r.Ultrafast)
	}
}

func (e *pricingEncoder) modelMap(m map[string]*Model) {
	if m == nil {
		e.uint(0)
		return
	}
	var totalRates uint64
	for _, mod := range m {
		if mod != nil {
			totalRates += uint64(len(mod.Rates))
		}
	}
	e.uint(uint64(len(m)) + 1)
	e.uint(totalRates)
	for k, mod := range m {
		e.str(k)
		if mod == nil {
			e.buf = append(e.buf, modelFlagNilModel)
			continue
		}
		var flags uint8
		if mod.FirstParty {
			flags |= modelFlagFirstParty
		}
		if mod.ID == k {
			flags |= modelFlagIDSameAsKey
		}
		e.buf = append(e.buf, flags)
		if flags&modelFlagIDSameAsKey == 0 {
			e.str(mod.ID)
		}
		if mod.Rates == nil {
			e.uint(0)
		} else {
			e.uint(uint64(len(mod.Rates)) + 1)
			for i := range mod.Rates {
				e.rate(&mod.Rates[i])
			}
		}
	}
}

func encodeDecodedRecord(key string, f fileFormat) []byte {
	est := 64 + len(key) + (len(f.Models)+len(f.ByProvider))*96 + len(f.Aliases)*48
	e := pricingEncoder{
		buf:     make([]byte, 0, est),
		interns: make(map[string]uint64, 64),
	}
	e.buf = append(e.buf, pricingCacheMagic...)
	e.str(key)
	e.int(int64(f.Schema))
	e.date(f.Updated)

	if f.Sources == nil {
		e.uint(0)
	} else {
		e.uint(uint64(len(f.Sources)) + 1)
		for _, s := range f.Sources {
			e.str(s)
		}
	}

	e.modelMap(f.Models)
	e.modelMap(f.ByProvider)

	if f.Aliases == nil {
		e.uint(0)
	} else {
		e.uint(uint64(len(f.Aliases)) + 1)
		for k, v := range f.Aliases {
			e.str(k)
			e.str(v)
		}
	}

	if f.Schedules == nil {
		e.uint(0)
	} else {
		e.uint(uint64(len(f.Schedules)) + 1)
		for k, sched := range f.Schedules {
			e.str(k)
			if sched.Days == nil {
				e.uint(0)
			} else {
				e.uint(uint64(len(sched.Days)) + 1)
				for _, day := range sched.Days {
					e.int(int64(day))
				}
			}
			if sched.Windows == nil {
				e.uint(0)
			} else {
				e.uint(uint64(len(sched.Windows)) + 1)
				for _, win := range sched.Windows {
					if win == nil {
						e.uint(0)
					} else {
						e.uint(uint64(len(win)) + 1)
						for _, part := range win {
							e.str(part)
						}
					}
				}
			}
		}
	}

	e.buf = append(e.buf, pricingCacheTrailer...)
	return e.buf
}

type pricingDecoder struct {
	buf     []byte
	interns []string
	err     error
}

func (d *pricingDecoder) fail() {
	if d.err == nil {
		d.err = errPricingCodec
	}
	d.buf = nil
}

func (d *pricingDecoder) uint() uint64 {
	v, n := binary.Uvarint(d.buf)
	if n <= 0 {
		d.fail()
		return 0
	}
	d.buf = d.buf[n:]
	return v
}

func (d *pricingDecoder) int() int64 {
	v, n := binary.Varint(d.buf)
	if n <= 0 {
		d.fail()
		return 0
	}
	d.buf = d.buf[n:]
	return v
}

func (d *pricingDecoder) bytes(n uint64) []byte {
	if n > uint64(len(d.buf)) {
		d.fail()
		return nil
	}
	b := d.buf[:n]
	d.buf = d.buf[n:]
	return b
}

func (d *pricingDecoder) byte() uint8 {
	if len(d.buf) == 0 {
		d.fail()
		return 0
	}
	b := d.buf[0]
	d.buf = d.buf[1:]
	return b
}

func (d *pricingDecoder) float() float64 {
	b := d.bytes(8)
	if len(b) != 8 {
		return 0
	}
	return math.Float64frombits(binary.LittleEndian.Uint64(b))
}

func (d *pricingDecoder) str() string {
	n := d.uint()
	b := d.bytes(n)
	if d.err != nil {
		return ""
	}
	return string(b)
}

func (d *pricingDecoder) intern() string {
	i := d.uint()
	switch {
	case d.err != nil:
		return ""
	case i < uint64(len(d.interns)):
		return d.interns[i]
	case i == uint64(len(d.interns)):
		s := d.str()
		if d.err != nil {
			return ""
		}
		d.interns = append(d.interns, s)
		return s
	default:
		d.fail()
		return ""
	}
}

func (d *pricingDecoder) date() Date {
	return Date{
		Y: int(d.int()),
		M: int(d.int()),
		D: int(d.int()),
	}
}

func (d *pricingDecoder) speedRate() *SpeedRate {
	mask := d.byte()
	s := &SpeedRate{}
	if mask&(1<<0) != 0 {
		s.In = d.float()
	}
	if mask&(1<<1) != 0 {
		s.Out = d.float()
	}
	if mask&(1<<2) != 0 {
		s.CacheRead = d.float()
	}
	if mask&(1<<3) != 0 {
		s.CacheWrite = d.float()
	}
	if mask&(1<<4) != 0 {
		s.TierIn = d.float()
	}
	if mask&(1<<5) != 0 {
		s.TierOut = d.float()
	}
	if mask&(1<<6) != 0 {
		s.TierCacheRead = d.float()
	}
	if mask&(1<<7) != 0 {
		s.TierCacheWrite = d.float()
	}
	return s
}

func (d *pricingDecoder) rate(dst *Rate) {
	mask := uint16(d.uint())
	dst.From = d.date()
	if mask&rateHasIn != 0 {
		dst.In = d.float()
	}
	if mask&rateHasOut != 0 {
		dst.Out = d.float()
	}
	if mask&rateHasCacheRead != 0 {
		dst.CacheRead = d.float()
	}
	if mask&rateHasCacheWrite != 0 {
		dst.CacheWrite = d.float()
	}
	if mask&rateHasCacheWrite1h != 0 {
		dst.CacheWrite1h = d.float()
	}
	if mask&rateHasTierThreshold != 0 {
		dst.TierThreshold = d.int()
	}
	if mask&rateHasTierIn != 0 {
		dst.TierIn = d.float()
	}
	if mask&rateHasTierOut != 0 {
		dst.TierOut = d.float()
	}
	if mask&rateHasTierCacheRead != 0 {
		dst.TierCacheRead = d.float()
	}
	if mask&rateHasTierCacheWrite != 0 {
		dst.TierCacheWrite = d.float()
	}
	if mask&rateHasSource != 0 {
		dst.Source = d.intern()
	}
	if mask&rateHasSchedule != 0 {
		dst.Schedule = d.intern()
	}
	if mask&rateHasOffPeak != 0 {
		dst.OffPeak = &OffPeakRate{
			In:         d.float(),
			Out:        d.float(),
			CacheRead:  d.float(),
			CacheWrite: d.float(),
		}
	}
	if mask&rateHasPriority != 0 {
		dst.Priority = d.speedRate()
	}
	if mask&rateHasUltrafast != 0 {
		dst.Ultrafast = d.speedRate()
	}
}

func (d *pricingDecoder) modelMap() map[string]*Model {
	enc := d.uint()
	if d.err != nil || enc == 0 {
		return nil
	}
	n := enc - 1
	totalRates := d.uint()
	// Every entry takes at least 2 bytes and every rate at least 4 bytes.
	if d.err != nil || n > uint64(len(d.buf)) || totalRates > uint64(len(d.buf)) {
		d.fail()
		return nil
	}
	m := make(map[string]*Model, n)
	models := make([]Model, n)
	rates := make([]Rate, totalRates)
	ratePos := uint64(0)
	for i := uint64(0); i < n; i++ {
		k := d.str()
		flags := d.byte()
		if d.err != nil {
			return nil
		}
		if flags&modelFlagNilModel != 0 {
			m[k] = nil
			continue
		}
		mod := &models[i]
		mod.FirstParty = flags&modelFlagFirstParty != 0
		if flags&modelFlagIDSameAsKey != 0 {
			mod.ID = k
		} else {
			mod.ID = d.str()
		}
		rEnc := d.uint()
		if d.err != nil {
			return nil
		}
		if rEnc > 0 {
			rCount := rEnc - 1
			if rCount == 0 {
				mod.Rates = []Rate{}
			} else {
				if ratePos+rCount > totalRates {
					d.fail()
					return nil
				}
				slice := rates[ratePos : ratePos+rCount : ratePos+rCount]
				ratePos += rCount
				for j := range slice {
					d.rate(&slice[j])
					if d.err != nil {
						return nil
					}
				}
				mod.Rates = slice
			}
		}
		m[k] = mod
	}
	return m
}

func decodeDecodedRecord(raw []byte, wantKey string) (fileFormat, bool) {
	if len(raw) < len(pricingCacheMagic)+len(pricingCacheTrailer) || !bytes.HasPrefix(raw, []byte(pricingCacheMagic)) {
		return fileFormat{}, false
	}
	d := pricingDecoder{
		buf:     raw[len(pricingCacheMagic):],
		interns: make([]string, 0, 64),
	}
	keyLen := d.uint()
	keyBytes := d.bytes(keyLen)
	if d.err != nil || string(keyBytes) != wantKey {
		return fileFormat{}, false
	}

	var f fileFormat
	f.Schema = int(d.int())
	f.Updated = d.date()

	if enc := d.uint(); d.err == nil && enc > 0 {
		n := enc - 1
		if n > uint64(len(d.buf)) {
			return fileFormat{}, false
		}
		f.Sources = make([]string, n)
		for i := range f.Sources {
			f.Sources[i] = d.str()
		}
	}

	f.Models = d.modelMap()
	f.ByProvider = d.modelMap()

	if enc := d.uint(); d.err == nil && enc > 0 {
		n := enc - 1
		if n > uint64(len(d.buf)) {
			return fileFormat{}, false
		}
		f.Aliases = make(map[string]string, n)
		for range n {
			k := d.str()
			v := d.str()
			if d.err != nil {
				return fileFormat{}, false
			}
			f.Aliases[k] = v
		}
	}

	if enc := d.uint(); d.err == nil && enc > 0 {
		n := enc - 1
		if n > uint64(len(d.buf)) {
			return fileFormat{}, false
		}
		f.Schedules = make(map[string]Schedule, n)
		for range n {
			k := d.str()
			var sched Schedule
			if dEnc := d.uint(); d.err == nil && dEnc > 0 {
				dn := dEnc - 1
				if dn > uint64(len(d.buf)) {
					return fileFormat{}, false
				}
				sched.Days = make([]int, dn)
				for i := range sched.Days {
					sched.Days[i] = int(d.int())
				}
			}
			if wEnc := d.uint(); d.err == nil && wEnc > 0 {
				wn := wEnc - 1
				if wn > uint64(len(d.buf)) {
					return fileFormat{}, false
				}
				sched.Windows = make([][]string, wn)
				for i := range sched.Windows {
					if pEnc := d.uint(); d.err == nil && pEnc > 0 {
						pn := pEnc - 1
						if pn > uint64(len(d.buf)) {
							return fileFormat{}, false
						}
						win := make([]string, pn)
						for j := range win {
							win[j] = d.str()
						}
						sched.Windows[i] = win
					}
				}
			}
			if d.err != nil {
				return fileFormat{}, false
			}
			f.Schedules[k] = sched
		}
	}

	if d.err != nil || string(d.bytes(uint64(len(pricingCacheTrailer)))) != pricingCacheTrailer || len(d.buf) != 0 {
		return fileFormat{}, false
	}
	return f, true
}
