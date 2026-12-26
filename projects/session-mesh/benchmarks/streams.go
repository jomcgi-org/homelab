package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/wrapperspb"
	"nhooyr.io/websocket"
)

var protocols = []string{"sse", "websocket", "grpc"}

const credential = "Bearer fixture"

func stream(parent context.Context, kind, addr, host string, ready func()) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	// Bound both the initial handshake and each subsequent heartbeat.
	watchdog := time.AfterFunc(10*time.Second, cancel)
	defer watchdog.Stop()
	beat := func() {
		watchdog.Reset(10 * time.Second)
		if ready != nil {
			ready()
			ready = nil
		}
	}
	headers := http.Header{"X-Mesh-Authorization": {credential}}
	switch kind {
	case "sse":
		req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+addr+"/events", nil)
		req.Host, req.Header = host, headers
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
			return fmt.Errorf("SSE %s", res.Status)
		}
		s := bufio.NewScanner(res.Body)
		for s.Scan() {
			if s.Text() != "data: alive" || !s.Scan() || s.Text() != "" {
				return errors.New("bad event")
			}
			beat()
		}
		return errors.New("event stream ended")
	case "websocket":
		c, _, err := websocket.Dial(ctx, "ws://"+addr+"/ws", &websocket.DialOptions{Host: host, HTTPHeader: headers})
		if err != nil {
			return err
		}
		defer c.CloseNow()
		for {
			if err = c.Write(ctx, websocket.MessageText, []byte("alive")); err != nil {
				return err
			}
			typ, b, err := c.Read(ctx)
			if err != nil || typ != websocket.MessageText || string(b) != "alive" {
				return fmt.Errorf("bad WebSocket echo: %v", err)
			}
			beat()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
	case "grpc":
		conn, err := grpc.NewClient("passthrough:///"+addr, grpc.WithAuthority(host), grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return err
		}
		defer conn.Close()
		ctx = metadata.AppendToOutgoingContext(ctx, "x-mesh-authorization", credential)
		s, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, echoPath)
		if err != nil {
			return err
		}
		if err = s.SendMsg(wrapperspb.String("alive")); err != nil {
			return err
		}
		if err = s.CloseSend(); err != nil {
			return err
		}
		for {
			var b wrapperspb.StringValue
			if err = s.RecvMsg(&b); err != nil {
				return err
			}
			if b.Value != "alive" {
				return errors.New("bad gRPC echo")
			}
			beat()
		}
	}
	return errors.New("unknown protocol")
}

type counts struct {
	opened, live, resets, failed atomic.Int64
	// The first reset after a stream opened. The later ones mostly repeat it.
	first atomic.Pointer[string]
}
type traffic struct {
	byProtocol [3]counts
	wg         sync.WaitGroup
	stop       context.CancelFunc
}

func (n *counts) reset(cause string) { n.first.CompareAndSwap(nil, &cause) }

func (t *traffic) live() int {
	return int(t.byProtocol[0].live.Load() + t.byProtocol[1].live.Load() + t.byProtocol[2].live.Load())
}

func (t *traffic) start(c config, routes int) error {
	ctx, cancel := context.WithCancel(context.Background())
	t.stop = cancel
	attempts := make(chan error, c.Streams)
	for i := range c.Streams {
		if i%20 == 0 {
			time.Sleep(50 * time.Millisecond)
		}
		p := i % 3
		count := &t.byProtocol[p]
		// Rotate protocols independently of ordinals.
		addr := c.Peers[(i/3)%3] + ":8080"
		t.wg.Go(func() {
			first := true
			for ctx.Err() == nil {
				up := false
				var began time.Time
				err := stream(ctx, protocols[p], addr, host(seed(i%routes)), func() {
					up, began = true, time.Now()
					count.live.Add(1)
					if first {
						count.opened.Add(1)
						attempts <- nil
						first = false
					}
				})
				if up {
					count.live.Add(-1)
				}
				if ctx.Err() != nil {
					return
				}
				if up {
					count.resets.Add(1)
					count.reset(fmt.Sprintf("%s after %s: %v", addr, time.Since(began).Round(time.Millisecond), err))
				} else {
					count.failed.Add(1)
				}
				if first {
					attempts <- fmt.Errorf("%s %s: %w", protocols[p], addr, err)
					return
				}
				if c.Mode != "soak" {
					return
				}
				time.Sleep(500 * time.Millisecond)
			}
		})
	}
	for range c.Streams {
		if err := <-attempts; err != nil {
			return err
		}
	}
	if t.live() != c.Streams {
		return errors.New("streams lost during ramp")
	}
	return nil
}

func (t *traffic) finish(r *result) {
	r.LiveAtEnd = t.live()
	t.stop()
	t.wg.Wait()
	r.Protocols = map[string]map[string]int64{}
	for i, name := range protocols {
		n := &t.byProtocol[i]
		r.Protocols[name] = map[string]int64{"opened": n.opened.Load(), "resets": n.resets.Load(), "failed": n.failed.Load()}
		r.Resets += n.resets.Load()
		// The report schema stays the same. The cause goes to the Job log.
		if cause := n.first.Load(); cause != nil {
			fmt.Fprintf(os.Stderr, "%d routes: first %s reset: %s\n", r.Routes, name, *cause)
		}
	}
}
