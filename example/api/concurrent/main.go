// Command concurrent shares one client between a Listen stream and several
// goroutines that run commands at the same time.
package main

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api"
)

func main() {
	client, err := api.Dial("192.168.88.1", "admin", "")
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Stream log messages while the other commands run.
	l, err := client.Listen(ctx, "/log/listen", nil,
		api.WithProplist("time", "topics", "message"),
	)
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		for sen := range l.Chan() {
			fmt.Println("log:", sen.Map["time"], sen.Map["message"])
		}
	}()

	// Run several commands on the same client at the same time.
	paths := []string{"/interface", "/ip/address", "/ip/route", "/system/resource"}
	var wg sync.WaitGroup
	for _, path := range paths {
		wg.Add(1)
		go func(path string) {
			defer wg.Done()
			reply, err := client.Print(ctx, path)
			if err != nil {
				log.Printf("%s: %v", path, err)
				return
			}
			fmt.Printf("%s: %d entries\n", path, len(reply.Re))
		}(path)
	}
	wg.Wait()

	// Stop the stream; the client stays usable.
	if err := l.Cancel(ctx); err != nil {
		log.Fatal(err)
	}
	if err := l.Err(); err != nil {
		log.Fatal(err)
	}

	reply, err := client.Print(ctx, "/system/identity")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("identity:", reply.Re[0].Map["name"])
}
