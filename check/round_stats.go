package check

import (
	"sync"
	"time"
)

type SourceCounts struct {
	Unique int `json:"unique"`
	Usable int `json:"usable"`
}

type ProtocolCounts struct {
	Checked int `json:"checked"`
	Alive   int `json:"alive"`
}

type RoundStats struct {
	QualityDir string `json:"-"`
	AuditDir string `json:"-"`
	Parsed    int                       `json:"parsed"`
	Unique    int                       `json:"unique"`
	Sources   map[string]SourceCounts   `json:"sources,omitempty"`
	Protocols map[string]ProtocolCounts `json:"protocols,omitempty"`
	Failures  map[string]int            `json:"failures,omitempty"`
	audit     *sourceAudit
	mu        sync.Mutex
}

func (s *RoundStats) recordProbe(proxy map[string]any, failure string, latency ...time.Duration) {
	if s == nil {
		return
	}
	if s.audit != nil {
		s.audit.probe(proxy, failure, latency...)
	}
	protocol, _ := proxy["type"].(string)
	s.countProbe(protocol, failure)
}

func (s *RoundStats) countProbe(protocol, failure string) {
	switch protocol {
	case "ss", "ssr", "vmess", "vless", "trojan", "http", "socks5", "snell",
		"hysteria", "hysteria2", "hy2", "tuic", "wireguard", "ssh", "mieru", "anytls", "masque", "trusttunnel":
	default:
		protocol = "other"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Protocols == nil {
		s.Protocols = make(map[string]ProtocolCounts)
		s.Failures = make(map[string]int)
	}
	counts := s.Protocols[protocol]
	counts.Checked++
	if failure == "" {
		counts.Alive++
	} else {
		s.Failures[failure]++
	}
	s.Protocols[protocol] = counts
}
