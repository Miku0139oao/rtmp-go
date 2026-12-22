package rtmp

import (
	"crypto/rand"
	"fmt"
	"io"
)

const (
	rtmpVersion   byte = 3
	handshakeSize      = 1536
)

// ServerHandshake performs the RTMP simple handshake from the server side.
// It reads C0+C1, writes S0+S1+S2, then reads C2.
func ServerHandshake(rw io.ReadWriter) error {
	var c0 [1]byte
	if _, err := io.ReadFull(rw, c0[:]); err != nil {
		return fmt.Errorf("rtmp handshake: read C0: %w", err)
	}
	if c0[0] != rtmpVersion {
		return fmt.Errorf("rtmp handshake: unsupported version %d", c0[0])
	}
	c1 := make([]byte, handshakeSize)
	if _, err := io.ReadFull(rw, c1); err != nil {
		return fmt.Errorf("rtmp handshake: read C1: %w", err)
	}

	// S0 + S1 + S2
	out := make([]byte, 0, 1+handshakeSize*2)
	out = append(out, rtmpVersion)
	s1 := make([]byte, handshakeSize)
	// time = 0, zero = 0 (bytes 0..7 remain zero); random payload follows.
	if _, err := rand.Read(s1[8:]); err != nil {
		return fmt.Errorf("rtmp handshake: random: %w", err)
	}
	out = append(out, s1...)
	out = append(out, c1...) // S2 echoes C1
	if _, err := rw.Write(out); err != nil {
		return fmt.Errorf("rtmp handshake: write S0/S1/S2: %w", err)
	}

	c2 := make([]byte, handshakeSize)
	if _, err := io.ReadFull(rw, c2); err != nil {
		return fmt.Errorf("rtmp handshake: read C2: %w", err)
	}
	return nil
}

// ClientHandshake performs the RTMP simple handshake from the client side.
// It writes C0+C1, reads S0+S1+S2, and writes C2 (echo of S1).
func ClientHandshake(rw io.ReadWriter) error {
	c1 := make([]byte, handshakeSize)
	if _, err := rand.Read(c1[8:]); err != nil {
		return fmt.Errorf("rtmp handshake: random: %w", err)
	}
	out := make([]byte, 0, 1+handshakeSize)
	out = append(out, rtmpVersion)
	out = append(out, c1...)
	if _, err := rw.Write(out); err != nil {
		return fmt.Errorf("rtmp handshake: write C0/C1: %w", err)
	}

	var s0 [1]byte
	if _, err := io.ReadFull(rw, s0[:]); err != nil {
		return fmt.Errorf("rtmp handshake: read S0: %w", err)
	}
	if s0[0] != rtmpVersion {
		return fmt.Errorf("rtmp handshake: unsupported server version %d", s0[0])
	}
	s1 := make([]byte, handshakeSize)
	if _, err := io.ReadFull(rw, s1); err != nil {
		return fmt.Errorf("rtmp handshake: read S1: %w", err)
	}
	s2 := make([]byte, handshakeSize)
	if _, err := io.ReadFull(rw, s2); err != nil {
		return fmt.Errorf("rtmp handshake: read S2: %w", err)
	}
	if _, err := rw.Write(s1); err != nil { // C2 echoes S1
		return fmt.Errorf("rtmp handshake: write C2: %w", err)
	}
	return nil
}
