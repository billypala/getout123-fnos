// Package clock 自己实现 SNTP 客户端，用来校准本机时钟偏移。
// 123 的闲时窗口按北京时间判定，机器时钟漂移会让窗口判断出错，所以需要网络校时。
// 只用标准库，UDP/123 的 48 字节报文自己拼。
package clock

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// NTP 纪元（1900-01-01）到 Unix 纪元的秒差。
const ntpEpochOffset = 2208988800

// DefaultHosts 默认校时源，国内可达性优先。
var DefaultHosts = []string{
	"ntp.aliyun.com",
	"ntp.tencent.com",
	"cn.pool.ntp.org",
	"time.windows.com",
}

// Source 一个校时源的探测结果。
type Source struct {
	Host  string `json:"host"`
	OK    bool   `json:"ok"`
	RTTms int64  `json:"rttMs"`
	Err   string `json:"-"`
}

// Snapshot 校时状态快照，字段与 CONTRACT.md /api/status 的 clock 节点一致。
type Snapshot struct {
	Synced      bool     `json:"synced"`
	OffsetMs    int64    `json:"offsetMs"`
	LastSyncAgo int64    `json:"lastSyncAgo"`
	Sources     []Source `json:"sources"`
}

// Clock 持有当前偏移量。零值可用（偏移为 0，未校时）。
type Clock struct {
	mu       sync.RWMutex
	offset   time.Duration
	synced   bool
	lastSync time.Time
	sources  []Source
	hosts    []string
	stopCh   chan struct{}
	started  bool
}

// New 创建时钟。hosts 为空时用 DefaultHosts。
func New(hosts []string) *Clock {
	if len(hosts) == 0 {
		hosts = append([]string(nil), DefaultHosts...)
	}
	return &Clock{hosts: hosts, stopCh: make(chan struct{})}
}

// Now 返回校正后的当前时间。未校时就是本机时间。
func (c *Clock) Now() time.Time {
	c.mu.RLock()
	off := c.offset
	c.mu.RUnlock()
	return time.Now().Add(off)
}

// Snapshot 返回当前校时状态，纯内存读取，不发起网络请求。
func (c *Clock) Snapshot() Snapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s := Snapshot{Synced: c.synced, OffsetMs: c.offset.Milliseconds(), Sources: append([]Source(nil), c.sources...)}
	if !c.lastSync.IsZero() {
		s.LastSyncAgo = int64(time.Since(c.lastSync).Seconds())
	}
	if s.Sources == nil {
		s.Sources = []Source{}
	}
	return s
}

// Start 立刻校时一次，之后每 interval 重新校时。
func (c *Clock) Start(interval time.Duration) {
	if interval <= 0 {
		interval = 10 * time.Minute
	}
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.mu.Unlock()

	go func() {
		_, _ = c.Sync(context.Background())
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-c.stopCh:
				return
			case <-t.C:
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				_, _ = c.Sync(ctx)
				cancel()
			}
		}
	}()
}

// Stop 停止后台校时。
func (c *Clock) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.started {
		return
	}
	c.started = false
	close(c.stopCh)
	c.stopCh = make(chan struct{})
}

// Sync 并发查询所有校时源，采用 RTT 最小的成功样本。
// 全部失败时保持原偏移并返回错误（不把已校好的偏移冲掉）。
func (c *Clock) Sync(ctx context.Context) (time.Duration, error) {
	hosts := c.hosts
	type result struct {
		src    Source
		offset time.Duration
	}
	results := make(chan result, len(hosts))
	var wg sync.WaitGroup
	for _, h := range hosts {
		wg.Add(1)
		go func(host string) {
			defer wg.Done()
			off, rtt, err := queryServer(ctx, host, 3*time.Second)
			r := result{src: Source{Host: host}}
			if err != nil {
				r.src.Err = err.Error()
			} else {
				r.src.OK = true
				r.src.RTTms = rtt.Milliseconds()
				r.offset = off
			}
			results <- r
		}(h)
	}
	wg.Wait()
	close(results)

	var best *result
	all := make([]Source, 0, len(hosts))
	for r := range results {
		all = append(all, r.src)
		if !r.src.OK {
			continue
		}
		rr := r
		if best == nil || rr.src.RTTms < best.src.RTTms {
			best = &rr
		}
	}
	// 成功源排前面，读起来更直观。
	okList := make([]Source, 0, len(all))
	badList := make([]Source, 0, len(all))
	for _, s := range all {
		if s.OK {
			okList = append(okList, s)
		} else {
			badList = append(badList, s)
		}
	}
	merged := append(okList, badList...)

	c.mu.Lock()
	c.sources = merged
	if best == nil {
		c.mu.Unlock()
		return 0, errors.New("所有校时源都不可达，继续使用本机时间")
	}
	c.offset = best.offset
	c.synced = true
	c.lastSync = time.Now()
	off := c.offset
	c.mu.Unlock()
	return off, nil
}

// queryServer 发一个 SNTP 请求并计算偏移量。
// 偏移 = ((t2-t1) + (t3-t4)) / 2，往返时延 = (t4-t1) - (t3-t2)。
func queryServer(ctx context.Context, host string, timeout time.Duration) (offset, rtt time.Duration, err error) {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "udp", net.JoinHostPort(host, "123"))
	if err != nil {
		return 0, 0, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
		return 0, 0, err
	}

	req := make([]byte, 48)
	req[0] = 0x1B // LI=0, VN=3, Mode=3(client)
	t1 := time.Now()
	putNTP(req[40:48], t1)
	if _, err := conn.Write(req); err != nil {
		return 0, 0, err
	}

	resp := make([]byte, 48)
	if _, err := io.ReadFull(conn, resp); err != nil {
		return 0, 0, err
	}
	t4 := time.Now()

	if mode := resp[0] & 0x07; mode != 4 && mode != 5 {
		return 0, 0, fmt.Errorf("响应 mode=%d，不是服务器应答", mode)
	}
	if stratum := resp[1]; stratum == 0 || stratum > 15 {
		return 0, 0, fmt.Errorf("响应 stratum=%d，源不可信", stratum)
	}
	// 校验 originate 字段，防止把上一个包的迟到响应当成这一次的。
	if !equalBytes(resp[24:32], req[40:48]) {
		return 0, 0, errors.New("originate 时间戳不匹配")
	}

	t2 := ntpToTime(resp[32:40])
	t3 := ntpToTime(resp[40:48])
	offset = (t2.Sub(t1) + t3.Sub(t4)) / 2
	rtt = t4.Sub(t1) - t3.Sub(t2)
	if rtt < 0 {
		rtt = 0
	}
	return offset, rtt, nil
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func putNTP(b []byte, t time.Time) {
	secs := uint32(t.Unix() + ntpEpochOffset)
	frac := uint32((int64(t.Nanosecond()) << 32) / int64(time.Second))
	binary.BigEndian.PutUint32(b[0:4], secs)
	binary.BigEndian.PutUint32(b[4:8], frac)
}

func ntpToTime(b []byte) time.Time {
	secs := binary.BigEndian.Uint32(b[0:4])
	frac := binary.BigEndian.Uint32(b[4:8])
	nano := int64(frac) * int64(time.Second) >> 32
	return time.Unix(int64(secs)-ntpEpochOffset, nano)
}
