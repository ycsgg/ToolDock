package toolbus

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"syscall"
)

// SendMsgWithFDs sends a newline-delimited JSON payload alongside optional file descriptors via SCM_RIGHTS.
func SendMsgWithFDs(conn *net.UnixConn, v any, fds ...int) error {
	payload, err := json.Marshal(v)
	if err != nil {
		return err
	}
	payload = append(payload, '\n')

	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}

	n, oobn, err := conn.WriteMsgUnix(payload, oob, nil)
	if err != nil {
		return err
	}
	if n != len(payload) {
		return fmt.Errorf("short write: %d/%d", n, len(payload))
	}
	if len(oob) > 0 && oobn != len(oob) {
		return fmt.Errorf("short oob write: %d/%d", oobn, len(oob))
	}
	return nil
}

// RecvMsgWithFDs reads one newline-delimited JSON message along with any SCM_RIGHTS file descriptors.
// Any bytes coalesced after the first newline are returned as leftover so the caller can feed them
// into a subsequent line reader without losing control frames.
func RecvMsgWithFDs(conn *net.UnixConn, dst any) ([]int, []byte, error) {
	var acc []byte
	var fds []int

	buf := make([]byte, 64*1024)
	oob := make([]byte, syscall.CmsgSpace(8*4))

	for {
		n, oobn, _, _, err := conn.ReadMsgUnix(buf, oob)
		if err != nil {
			closeAll(fds)
			return nil, nil, err
		}
		if oobn > 0 {
			cmsgs, err := syscall.ParseSocketControlMessage(oob[:oobn])
			if err != nil {
				closeAll(fds)
				return nil, nil, fmt.Errorf("parse control message: %w", err)
			}
			for _, cmsg := range cmsgs {
				parsed, err := syscall.ParseUnixRights(&cmsg)
				if err != nil {
					closeAll(fds)
					return nil, nil, fmt.Errorf("parse unix rights: %w", err)
				}
				fds = append(fds, parsed...)
			}
		}
		if n == 0 {
			closeAll(fds)
			if len(acc) == 0 {
				return nil, nil, io.EOF
			}
			return nil, nil, fmt.Errorf("unexpected EOF during handshake")
		}
		acc = append(acc, buf[:n]...)
		if idx := bytes.IndexByte(acc, '\n'); idx >= 0 {
			line := acc[:idx]
			leftover := append([]byte(nil), acc[idx+1:]...)
			if err := json.Unmarshal(line, dst); err != nil {
				closeAll(fds)
				return nil, nil, fmt.Errorf("unmarshal handshake: %w", err)
			}
			return fds, leftover, nil
		}
		if len(acc) > 1024*1024 {
			closeAll(fds)
			return nil, nil, fmt.Errorf("handshake message exceeds 1MB limit")
		}
	}
}

func closeAll(fds []int) {
	for _, fd := range fds {
		_ = syscall.Close(fd)
	}
}
