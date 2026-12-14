package telemetry

import "time"

type counters struct {
	cpuNS, rss, received, sent int64
	processOK, trafficOK       bool
}

type sampler struct {
	pid    int
	device string
	at     time.Time
	last   counters
}

func (r *Recorder) Core(pid int, device string, fast bool) func() {
	if r == nil {
		return func() {}
	}
	now := time.Now()
	d := r.day(now)
	d.CoreStarts++
	if r.startedCore {
		d.Restarts++
		if fast {
			d.FastRestarts++
		}
	}
	r.startedCore = true
	r.resources = sampler{pid: pid, device: device}
	r.resources.sample(d, now, true)
	return func() {
		end := time.Now()
		r.resources.sample(r.day(end), end, true)
		r.resources = sampler{}
	}
}

func (s *sampler) sample(d *Day, now time.Time, force bool) {
	if s.pid == 0 || !force && now.Sub(s.at) < 30*time.Second {
		return
	}
	s.update(d, now, readCounters(s.pid, s.device))
}

func (s *sampler) update(d *Day, now time.Time, c counters) {
	last := s.last
	if c.processOK {
		d.Samples++
		d.PeakRSS = max(d.PeakRSS, c.rss)
		if last.processOK && c.cpuNS >= last.cpuNS {
			d.CPUTimeNS += c.cpuNS - last.cpuNS
			d.SampleTimeNS += now.Sub(s.at).Nanoseconds()
		}
	}
	if c.trafficOK && last.trafficOK && c.received >= last.received && c.sent >= last.sent {
		d.TrafficSamples++
		d.Received += c.received - last.received
		d.Sent += c.sent - last.sent
	}
	s.at, s.last = now, c
}
