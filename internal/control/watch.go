package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// StatusEvent is one enrollment.status frame of WatchEnrollment.
type StatusEvent struct {
	ID     string
	Status string
}

// Watch opens the enrollment status stream and calls onEvent for every
// status frame until the stream ends, ctx is done or onEvent returns false.
// lastEventID resumes a previous stream; the first frame always carries the
// current status. Watch returns nil when onEvent stopped the stream and
// io.ErrUnexpectedEOF when the server closed it.
func (c *Client) Watch(ctx context.Context, enrollmentID, claimProof, lastEventID string, onEvent func(StatusEvent) bool) error {
	const op = "WatchEnrollment"
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, c.endpoint("agent", "v1", "enrollments", enrollmentID, "events"), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+claimProof)
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}

	// Only the wait for response headers is bounded; the stream itself
	// stays open until a terminal status.
	opened := make(chan struct{})
	timer := time.AfterFunc(streamOpenTimeout, func() {
		select {
		case <-opened:
		default:
			cancel()
		}
	})
	resp, err := c.http.Do(req)
	close(opened)
	timer.Stop()
	if err != nil {
		return &TransportError{Operation: op, Err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return readAPIError(op, resp)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return errors.New("WatchEnrollment: unexpected content type")
	}

	reader := bufio.NewReader(resp.Body)
	var id, event string
	var data strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return &TransportError{Operation: op, Err: err}
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if event == "enrollment.status" && data.Len() > 0 {
				var frame struct {
					EnrollmentID string `json:"enrollment_id"`
					Status       string `json:"status"`
				}
				if json.Unmarshal([]byte(data.String()), &frame) == nil && frame.EnrollmentID == enrollmentID {
					if !onEvent(StatusEvent{ID: id, Status: frame.Status}) {
						return nil
					}
				}
			}
			id, event = "", ""
			data.Reset()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value := line, ""
		if i := strings.IndexByte(line, ':'); i >= 0 {
			field, value = line[:i], strings.TrimPrefix(line[i+1:], " ")
		}
		switch field {
		case "id":
			id = value
		case "event":
			event = value
		case "data":
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(value)
		}
	}
}
