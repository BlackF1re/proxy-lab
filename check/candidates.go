package check

import (
	"context"
	"errors"
	"fmt"
	"os"

	proxyutils "github.com/BlackF1re/proxy-lab/proxy"
	"gopkg.in/yaml.v3"
)

const maxCandidateSpoolBytes = 128 << 20

type candidateRecord struct {
	offset int64
	size   int
}

type candidateSpool struct {
	audit      *sourceAudit
	file       *os.File
	records    []candidateRecord
	priorities []uint8
	totals     map[string]int
	seen       proxyutils.ConfigSet
	size       int64
	total      int
}

func newCandidateSpool() (*candidateSpool, error) {
	file, err := os.CreateTemp("", "subs-check-candidates-*")
	if err != nil {
		return nil, err
	}
	// On Unix the checker can keep using the descriptor without a directory
	// entry. A forced shutdown then also releases the private candidate file.
	_ = os.Remove(file.Name())
	return &candidateSpool{
		file: file, totals: make(map[string]int), seen: make(proxyutils.ConfigSet),
	}, nil
}

func (s *candidateSpool) close() {
	s.file.Close()
	_ = os.Remove(s.file.Name())
}

func (s *candidateSpool) add(ctx context.Context, nodes []map[string]any) error {
	s.total += len(nodes)
	for _, node := range nodes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.audit != nil {
			if lowMemoryProfile() && len(s.audit.nodes)>=8192 && s.audit.nodes[proxyutils.ConfigID(node)]==nil{return fmt.Errorf("low-memory candidate budget exceeded (8192 unique candidates); select smaller source groups or use a desktop")}
			s.audit.add(node)
			server,_:=node["server"].(string)
			// Malformed input is counted separately and never enters the queue.
			if server=="" || proxyutils.ConfigID(node)=="" {continue}
		}
		if !s.seen.Add(node) {
			continue
		}
		if s.audit.deferPreviousFailure(node) {
			continue
		}
		data, err := yaml.Marshal(node)
		if err != nil {
			return errors.New("не удалось подготовить конфигурацию к проверке")
		}
		limit := int64(maxCandidateSpoolBytes)
		if s.audit != nil && !lowMemoryProfile() {
			limit = 2 << 30
		}
		if s.size+int64(len(data)) > limit {
			return fmt.Errorf("очередь проверки превышает %d МиБ", limit>>20)
		}
		if _, err := s.file.Write(data); err != nil {
			return fmt.Errorf("не удалось записать очередь проверки: %w", err)
		}
		s.records = append(s.records, candidateRecord{offset: s.size, size: len(data)})
		var priority uint8
		if s.audit != nil {
			if n := s.audit.nodes[proxyutils.ConfigID(node)]; n != nil {
				priority = n.priority
			}
		}
		s.priorities = append(s.priorities, priority)
		s.size += int64(len(data))
		if source, ok := node["sub_url"].(string); ok {
			s.totals[source]++
		}
	}
	return nil
}

func (s *candidateSpool) read(index int) (map[string]any, error) {
	record := s.records[index]
	data := make([]byte, record.size)
	if _, err := s.file.ReadAt(data, record.offset); err != nil {
		return nil, fmt.Errorf("не удалось прочитать очередь проверки: %w", err)
	}
	var node map[string]any
	if err := yaml.Unmarshal(data, &node); err != nil {
		return nil, errors.New("не удалось разобрать запись из очереди проверки")
	}
	return node, nil
}
