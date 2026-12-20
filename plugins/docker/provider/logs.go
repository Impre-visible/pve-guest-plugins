// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Impre-visible/pve-guest-plugins/pkg/provider"
)

const (
	defaultTail = 500
	maxTail     = 5000
	// maxLineBytes cuts pathological lines (minified JSON, binary output…).
	maxLineBytes = 16 << 10
)

func clampTail(n int) int {
	if n <= 0 {
		return defaultTail
	}
	if n > maxTail {
		return maxTail
	}
	return n
}

// containerLogs returns the last tail lines of one container. Docker
// multiplexes stdout and stderr in 8-byte-header frames unless the container
// has a TTY, in which case the stream is raw.
func (c *client) containerLogs(ctx context.Context, id string, tty bool, tail int, label string) ([]provider.LogLine, error) {
	q := url.Values{
		"stdout":     {"1"},
		"stderr":     {"1"},
		"timestamps": {"1"},
		"tail":       {strconv.Itoa(tail)},
	}
	body, err := c.do(ctx, "/containers/"+url.PathEscape(id)+"/logs", q)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	r := io.LimitReader(body, 64<<20)

	if tty {
		return splitLines(r, labelOr(label, "stdout")), nil
	}
	return demux(r, label)
}

func labelOr(label, stream string) string {
	if label != "" {
		return label
	}
	return stream
}

// demux reads Docker's multiplexed log stream.
func demux(r io.Reader, label string) ([]provider.LogLine, error) {
	var (
		lines   []provider.LogLine
		partial = map[byte]*bytes.Buffer{}
		hdr     [8]byte
	)
	flush := func(stream byte, final bool) {
		buf := partial[stream]
		if buf == nil {
			return
		}
		for {
			data := buf.Bytes()
			i := bytes.IndexByte(data, '\n')
			if i < 0 {
				if final && buf.Len() > 0 {
					lines = append(lines, parseLine(string(data), labelOr(label, streamName(stream))))
					buf.Reset()
				}
				return
			}
			lines = append(lines, parseLine(string(data[:i]), labelOr(label, streamName(stream))))
			buf.Next(i + 1)
		}
	}
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				break
			}
			return lines, err
		}
		stream := hdr[0]
		size := binary.BigEndian.Uint32(hdr[4:])
		buf := partial[stream]
		if buf == nil {
			buf = &bytes.Buffer{}
			partial[stream] = buf
		}
		if _, err := io.CopyN(buf, r, int64(size)); err != nil {
			break
		}
		flush(stream, false)
	}
	for stream := range partial {
		flush(stream, true)
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].T < lines[j].T })
	return lines, nil
}

func streamName(s byte) string {
	switch s {
	case 1:
		return "stdout"
	case 2:
		return "stderr"
	default:
		return "stdin"
	}
}

func splitLines(r io.Reader, stream string) []provider.LogLine {
	var lines []provider.LogLine
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		lines = append(lines, parseLine(sc.Text(), stream))
	}
	return lines
}

// parseLine splits the RFC 3339 timestamp Docker prepends when asked to.
func parseLine(s, stream string) provider.LogLine {
	s = strings.TrimRight(s, "\r")
	line := provider.LogLine{S: stream, M: s}
	if ts, rest, ok := strings.Cut(s, " "); ok {
		if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			line.T = t.UnixMilli()
			line.M = rest
		}
	}
	if len(line.M) > maxLineBytes {
		line.M = strings.ToValidUTF8(line.M[:maxLineBytes], "") + "…"
	}
	return line
}

// lastN keeps the last n lines of a time-sorted slice.
func lastN(lines []provider.LogLine, n int) []provider.LogLine {
	if len(lines) > n {
		return lines[len(lines)-n:]
	}
	return lines
}
