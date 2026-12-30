package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"strconv"
	"time"
)

// aliveLoop tells systemd that openraidd still answers (WatchdogSec= in its
// unit). When the web UI stops answering, the message stops and systemd
// restarts openraidd; the disks, shares and apps go on meanwhile.
func aliveLoop(ctx context.Context, alive func(context.Context) error) {
	socket := os.Getenv("NOTIFY_SOCKET")
	usec, err := strconv.ParseInt(os.Getenv("WATCHDOG_USEC"), 10, 64)
	// Not for the programs openraidd starts.
	_ = os.Unsetenv("NOTIFY_SOCKET")
	_ = os.Unsetenv("WATCHDOG_USEC")
	_ = os.Unsetenv("WATCHDOG_PID")
	if socket == "" || err != nil || usec <= 0 {
		return // no watchdog (development)
	}
	t := time.NewTicker(time.Duration(usec) * time.Microsecond / 5)
	defer t.Stop()
	for {
		if err := alive(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("the web UI does not answer itself", "err", err)
		} else if err := sdNotify(socket, "WATCHDOG=1"); err != nil {
			slog.Warn("systemd watchdog", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func sdNotify(socket, msg string) error {
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.Write([]byte(msg))
	return err
}
