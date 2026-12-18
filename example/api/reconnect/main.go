// Command reconnect shows a long-running program that keeps one api.Client
// for its whole life, the way an ISP billing or monitoring service would.
//
// It does three things at once on the same client:
//
//   - polls /system/resource every few seconds,
//   - runs several workers that read PPPoE sessions in parallel,
//   - follows the router log with Listen, and starts that stream again
//     after every reconnect.
//
// Run it, then reboot the router or disable and enable the api service
// (/ip/service disable api; /ip/service enable api). The calls that were
// running fail, the next ones reconnect, and the log stream comes back.
// Stop it with Ctrl+C.
//
// The client also limits how many commands wait on the router at once and
// closes the connection if the router stops answering, so the example holds
// up with hundreds of workers (-workers 500).
//
//	go run ./example/api/reconnect -addr 192.168.88.1 -user admin -pass secret
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"os"
	"os/signal"
	"sync"
	"time"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api"
)

// main reads the router address and credentials from flags and runs the
// example until Ctrl+C.
func main() {
	addr := flag.String("addr", "192.168.88.1", "router address, host or host:port")
	user := flag.String("user", "admin", "API user")
	pass := flag.String("pass", "", "API password")
	workers := flag.Int("workers", 4, "goroutines reading PPPoE sessions")
	flag.Parse()

	if err := run(*addr, *user, *pass, *workers); err != nil {
		log.Fatal(err)
	}
}

// run connects with WithReconnect and starts the poller, the PPPoE workers
// and the log stream on the same client. It returns when ctx is canceled.
func run(addr, user, pass string, workers int) error {
	// Stop everything on Ctrl+C.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// reconnected is signaled after each successful reconnect, so the log
	// stream can be started again. The function runs in its own goroutine.
	reconnected := make(chan struct{}, 1)

	client, err := api.DialContext(ctx, addr, user, pass,
		api.WithTimeout(5*time.Second), // bounds every dial and login, including reconnects
		api.WithReconnect(true),
		// At most 100 commands wait on the router at once; other workers
		// queue in the client. RouterOS 6 can stop answering a connection
		// flooded with many hundreds.
		api.WithMaxInFlight(100),
		// If the router does not answer a /cancel within 10 seconds it has
		// stopped answering: close the connection so the next call
		// reconnects instead of every call waiting out its own timeout.
		api.WithCancelTimeout(10*time.Second),
		api.WithOnReconnect(func() {
			log.Println("reconnected")
			select {
			case reconnected <- struct{}{}:
			default:
			}
		}),
	)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	var wg sync.WaitGroup
	wg.Add(2 + workers)
	go func() { defer wg.Done(); pollResources(ctx, client) }()
	go func() { defer wg.Done(); followLog(ctx, client, reconnected) }()
	for i := range workers {
		go func() { defer wg.Done(); readSessions(ctx, client, i) }()
	}
	wg.Wait()
	return nil
}

// pollResources prints uptime and CPU load every few seconds.
func pollResources(ctx context.Context, client *api.Client) {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		reply, err := call(ctx, func(ctx context.Context) (*api.Reply, error) {
			return client.Print(ctx, "/system/resource", api.WithProplist("uptime", "cpu-load"))
		})
		if err != nil {
			report("resource", err)
			continue
		}
		re := reply.Re[0].Map
		log.Printf("uptime %s, cpu %s%%", re["uptime"], re["cpu-load"])
	}
}

// readSessions counts active PPPoE sessions, as a billing job would.
func readSessions(ctx context.Context, client *api.Client, id int) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		reply, err := call(ctx, func(ctx context.Context) (*api.Reply, error) {
			return client.Print(ctx, "/ppp/active", api.WithProplist("name", "address"))
		})
		if err != nil {
			report("ppp worker", err)
			continue
		}
		log.Printf("ppp worker %d: %d active sessions", id, len(reply.Re))
	}
}

// followLog prints router log messages. A stream ends when the connection
// is lost; it is started again after the client reconnects.
func followLog(ctx context.Context, client *api.Client, reconnected <-chan struct{}) {
	for {
		l, err := client.Listen(ctx, "/log/listen", nil)
		if err != nil {
			report("log", err)
		} else {
			for sen := range l.Chan() {
				log.Printf("router log: %s", sen.Map["message"])
			}
			if err := l.Err(); err != nil {
				report("log stream ended", err)
			}
		}

		// Wait for the next reconnect, or retry after a while in case the
		// stream ended for another reason.
		select {
		case <-ctx.Done():
			return
		case <-reconnected:
		case <-time.After(10 * time.Second):
		}
	}
}

// call runs one command with its own deadline, so a router that stops
// answering cannot hold a goroutine forever.
func call(ctx context.Context, fn func(context.Context) (*api.Reply, error)) (*api.Reply, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return fn(ctx)
}

// report logs an error and says what kind it is. The command that was
// running when the connection dropped fails, and so do calls while the
// router is still unreachable; the client reconnects by itself, so the
// caller only tries again later. A command that changes the router (add,
// set, remove) is not retried blindly: check the router's state first.
func report(what string, err error) {
	var de *api.DeviceError
	var fe *api.FatalError
	switch {
	case errors.Is(err, context.Canceled):
		// Shutting down.
	case errors.As(err, &de):
		log.Printf("%s: router refused the command: %s", what, de.Message)
	case errors.As(err, &fe):
		log.Printf("%s: router closed the session: %s", what, fe.Message)
	case errors.Is(err, api.ErrCancelTimeout):
		log.Printf("%s: router stopped answering, connection closed; will reconnect", what)
	case errors.Is(err, net.ErrClosed):
		log.Printf("%s: client closed", what)
	default:
		log.Printf("%s: connection problem, will retry: %v", what, err)
	}
}
