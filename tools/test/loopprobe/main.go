// Command loopprobe dials each TCP address it is given and prints one line
// for each: "CONNECTED <addr>" or "refused <addr>: <error>". It is a static
// binary that the lima e2e imports as a one-file image, so a rootless podman
// container with Lever's pasta drop-in can test whether it reaches the
// guest's loopback.
package main

import (
	"fmt"
	"net"
	"os"
	"time"
)

func main() {
	for _, a := range os.Args[1:] {
		c, err := net.DialTimeout("tcp", a, 3*time.Second)
		if err != nil {
			fmt.Printf("refused %s: %v\n", a, err)
			continue
		}
		c.Close()
		fmt.Printf("CONNECTED %s\n", a)
	}
}
