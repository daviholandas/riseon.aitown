package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	batchSize = 32
	maxBody   = 8192
)

type heartbeat struct {
	snapshot
	Test bool `json:"test,omitempty"`
}

// Delegate DNS to systemd-resolved over its local socket. The report UID's
// packets are restricted independently by nftables to outbound TCP/443.
func dialHTTPS(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || port != "443" {
		return nil, errors.New("report requires TCP/443")
	}
	if ip := net.ParseIP(host); ip != nil {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, address)
	}
	for _, family := range []string{"A", "AAAA"} {
		lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
		data, err := exec.CommandContext(lookup, "/usr/bin/resolvectl", "query", "--json=short", "--type="+family, "--", host).Output()
		cancel()
		if err != nil {
			continue
		}
		decode := json.NewDecoder(bytes.NewReader(data))
		for {
			var entry struct{ Address []byte }
			if decode.Decode(&entry) != nil {
				break
			}
			if len(entry.Address) != net.IPv4len && len(entry.Address) != net.IPv6len {
				continue
			}
			conn, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, net.JoinHostPort(net.IP(entry.Address).String(), port))
			if err == nil {
				return conn, nil
			}
		}
	}
	return nil, errors.New("HTTPS connection failed")
}

func sign(key []byte, origin, stamp string, body []byte) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("v1\n" + origin + "\n" + stamp + "\n"))
	m.Write(body)
	return hex.EncodeToString(m.Sum(nil))
}

func report(test bool) error {
	endpoint, err := url.Parse(os.Getenv("WATCHDOG_ENDPOINT"))
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil ||
		(endpoint.Port() != "" && endpoint.Port() != "443") || endpoint.Path != "/v1/heartbeat" ||
		endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return errors.New("invalid report endpoint")
	}
	key, err := os.ReadFile(filepath.Join(os.Getenv("CREDENTIALS_DIRECTORY"), "send-key"))
	if err != nil {
		return errors.New("send credential unavailable")
	}
	key = bytes.TrimSpace(key)
	if len(key) != 64 {
		return errors.New("invalid send credential")
	}
	packet := heartbeat{Test: test}
	ackPath := filepath.Join(reportDir, "ack.json")
	if !test {
		if err := readJSON(filepath.Join(stateDir, "status.json"), &packet.snapshot); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("check status unreadable")
		}
		var ack cursor
		if readJSON(ackPath, &ack) == nil && ack.Stream == packet.Stream {
			for len(packet.Events) > 0 && packet.Events[0].Seq <= ack.Seq {
				packet.Events = packet.Events[1:]
			}
		}
		packet.Events = packet.Events[:min(batchSize, len(packet.Events))]
	}
	if packet.Events == nil {
		packet.Events = []event{}
	}
	body, err := marshalBounded(&packet)
	if err != nil {
		return err
	}
	stamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	origin := strings.TrimSpace(os.Getenv("WATCHDOG_ORIGIN"))
	request, err := http.NewRequest(http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return errors.New("cannot create report request")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Watchdog-Origin", origin)
	request.Header.Set("X-Watchdog-Time", stamp)
	request.Header.Set("X-Watchdog-Signature", sign(key, origin, stamp, body))
	client := &http.Client{
		Timeout:       12 * time.Second,
		Transport:     &http.Transport{DialContext: dialHTTPS, TLSHandshakeTimeout: 5 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(request)
	if err != nil {
		return errors.New("HTTPS report failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		return errors.New("report rejected (HTTP " + strconv.Itoa(response.StatusCode) + ")")
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 1024))
	if len(packet.Events) == 0 {
		return nil
	}
	return writeJSON(ackPath, cursor{packet.Stream, packet.Events[len(packet.Events)-1].Seq}, 0644)
}

func marshalBounded(packet *heartbeat) ([]byte, error) {
	body, err := json.Marshal(packet)
	if err != nil {
		return nil, err
	}
	for len(body) > maxBody && len(packet.Events) > 1 {
		packet.Events = packet.Events[:len(packet.Events)-1]
		body, err = json.Marshal(packet)
		if err != nil {
			return nil, err
		}
	}
	if len(body) > maxBody {
		return nil, errors.New("report body exceeds size limit")
	}
	return body, nil
}
