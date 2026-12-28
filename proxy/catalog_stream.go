package proxies

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"time"

	"github.com/metacubex/mihomo/common/convert"
	"gopkg.in/yaml.v3"
)

type streamKey struct{}
type streamInput struct {
	dir    string
	window LabSourceWindow
}

// Keep the ordinary parser for small and chunked responses. Large sources
// never become authoritative snapshots: only refresh rows actually seen.
func (s *streamInput) read(ctx context.Context, body io.Reader, v *LabSourceVersion) ([]byte, error) {
	const threshold = 1 << 20
	const maxRead = 32 << 20
	limited := &io.LimitedReader{R: body, N: maxRead + 1}
	defer func() { recordLabSourceBytes(ctx, int(maxRead+1-limited.N)) }()
	prefix, err := io.ReadAll(io.LimitReader(limited, threshold+1))
	if err != nil || len(prefix) <= threshold {
		return prefix, err
	}
	start := time.Now()
	defer recordSourceTiming(ctx, SourceDecode, start)
	path, n, _, _, err := spoolNodes(ctx, s.dir, nil, io.MultiReader(bytes.NewReader(prefix), limited), &s.window)
	if limited.N == 0 {
		return nil, errSubscriptionTooLarge
	}
	if err != nil {
		return nil, err
	}
	*v = LabSourceVersion{Windowed: true, Offset: s.window.Offset, NextOffset: s.window.NextOffset, Spool: path, Count: n}
	return nil, nil
}

// Map URL-safe and unpadded subscriptions to a streaming standard decoder.
type catalogBase64 struct {
	r   io.Reader
	mod int
	pad int
}

func (b *catalogBase64) Read(p []byte) (int, error) {
	for len(p) > 0 {
		if b.pad > 0 {
			p[0] = '='
			b.pad--
			return 1, nil
		}
		n, err := b.r.Read(p)
		k := 0
		for _, c := range p[:n] {
			switch c {
			case ' ', '\t', '\n', '\r':
				continue
			case '-':
				c = '+'
			case '_':
				c = '/'
			}
			p[k] = c
			k++
		}
		b.mod = (b.mod + k) % 4
		if err == io.EOF && b.mod > 0 {
			b.pad = 4 - b.mod
			b.mod = 0
			err = nil
		}
		if k > 0 || err != nil {
			return k, err
		}
	}
	return 0, nil
}

func walkCatalogStream(ctx context.Context, src io.Reader, emit func(map[string]any, bool) error) error {
	br := bufio.NewReaderSize(src, 8192)
	peek, _ := br.Peek(1024)
	if bytes.HasPrefix(peek, []byte{0xef, 0xbb, 0xbf}) {
		br.Discard(3)
		peek = peek[3:]
	}
	first := bytes.TrimSpace(peek)
	if len(first) > 48 && !bytes.ContainsAny(first[:48], ":#{}[]") {
		src = base64.NewDecoder(base64.StdEncoding, &catalogBase64{r: br})
	} else {
		src = br
	}
	scan := bufio.NewScanner(src)
	scan.Buffer(make([]byte, 32<<10), 256<<10)
	var block bytes.Buffer
	indent := -1
	header, uris, oversized := false, false, false
	flush := func() error {
		if block.Len() == 0 || oversized {
			return nil
		}
		var list []map[string]any
		if yaml.Unmarshal(block.Bytes(), &list) != nil || len(list) != 1 || list[0] == nil {
			return nil
		}
		return emit(list[0], false)
	}
	for scan.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := scan.Bytes()
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 || trimmed[0] == '#' {
			continue
		}
		spaces := len(line) - len(bytes.TrimLeft(line, " "))
		if !header {
			if spaces == 0 && (bytes.Equal(trimmed, []byte("proxies:")) || bytes.HasPrefix(trimmed, []byte("proxies: #"))) {
				header = true
				continue
			}
			if !catalogURIScheme.Match(trimmed) {
				continue
			}
			uris = true
			nodes, e := convert.ConvertsV2Ray(trimmed)
			if e != nil {
				continue
			}
			for _, node := range nodes {
				if err := emit(node, true); err != nil {
					return err
				}
			}
			continue
		}
		item := bytes.Equal(trimmed, []byte("-")) || bytes.HasPrefix(trimmed, []byte("- "))
		if item && (indent < 0 || spaces == indent) {
			if err := flush(); err != nil {
				return err
			}
			indent = spaces
			block.Reset()
			oversized = false
		} else if spaces == 0 {
			return flush()
		}
		if indent >= 0 {
			if block.Len()+len(line)+1 > 256<<10 {
				oversized = true
			}
			if !oversized {
				block.Write(line)
				block.WriteByte('\n')
			}
		}
	}
	if err := scan.Err(); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return errComplexCatalog
		}
		return err
	}
	if !uris && !header {
		return errComplexCatalog
	}
	return flush()
}
