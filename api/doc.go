// Package api is a client for the MikroTik RouterOS API Protocol, the binary
// protocol on port 8728 (plain TCP) and 8729 (TLS). It works with RouterOS 6
// and 7, and logs in with the plain-text method (RouterOS 6.43 and later) or
// the older MD5 challenge.
//
//	client, err := api.Dial("192.168.88.1", "admin", "password")
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer client.Close()
//
//	reply, err := client.Print(ctx, "/ip/address",
//	    api.WithProplist("address", "interface"),
//	)
//
// A Client keeps one connection and is safe for concurrent use: commands and
// Listen streams from different goroutines share the connection, and each
// reply is matched to its command by .tag.
//
// A long-running program can keep one Client for its whole life. With
// WithReconnect, the next command after a reboot or a dropped link dials and
// logs in again; commands that were running are never sent twice.
//
// When many goroutines share a Client, WithMaxInFlight limits how many
// commands wait on the router at once, and WithCancelTimeout closes a
// connection the router has stopped answering. RouterOS 6 can go quiet when
// a connection is flooded with commands; a limit of 50 kept it answering in
// our tests:
//
//	client, err := api.Dial("192.168.88.1", "admin", "password",
//	    api.WithMaxInFlight(50),
//	    api.WithCancelTimeout(10*time.Second),
//	    api.WithReconnect(true),
//	)
package api
