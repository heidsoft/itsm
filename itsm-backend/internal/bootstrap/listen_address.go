package bootstrap

import (
	"os"
	"strconv"
)

func apiListenAddress(port int) string {
	host := ""
	if os.Getenv("ITSM_LOCAL_ONLY") == "true" {
		host = "127.0.0.1"
	}
	return host + ":" + strconv.Itoa(port)
}
