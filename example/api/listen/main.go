// Command listen streams interface changes from a router until Ctrl+C,
// then cancels the stream and prints how it ended.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"

	"github.com/Cepat-Kilat-Teknologi/go-routeros/api"
)

func main() {
	client, err := api.Dial("192.168.88.1", "admin", "")
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	// Canceling ctx (Ctrl+C) sends /cancel for the running command.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	l, err := client.Listen(ctx, "/interface/listen", nil,
		// A removed interface is reported with only .id and .dead.
		api.WithProplist(".id", ".dead", "name", "running", "disabled"),
	)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Println("Listening for interface changes, Ctrl+C to stop")
	for sen := range l.Chan() {
		if _, dead := sen.Get(".dead"); dead {
			fmt.Printf("removed %s\n", sen.Map[".id"])
			continue
		}
		fmt.Printf("%s running=%s disabled=%s\n",
			sen.Map["name"], sen.Map["running"], sen.Map["disabled"])
	}

	if err := l.Err(); err != nil {
		log.Fatal(err)
	}
	fmt.Println("stopped")
}
