package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"

	"tim/internal/gate"
	"tim/internal/helper"
	"tim/internal/probe"
)

// version is set when the image is built.
var version = "dev"

func main() {
	log.SetFlags(log.LstdFlags)
	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "helper":
		var c helper.Config
		if c, err = helper.LoadConfig(); err == nil {
			err = helper.Run(c)
		}
	case "gate":
		err = runGate()
	case "probe":
		skip := ""
		if len(os.Args) > 2 {
			skip = os.Args[2]
		}
		err = json.NewEncoder(os.Stdout).Encode(probe.Run(skip))
	case "serve":
		err = serve()
	default:
		err = fmt.Errorf("usage: tim serve | helper | gate | probe")
	}
	if err != nil {
		log.Fatal(err)
	}
}

func runGate() error {
	c := gate.Config{
		Domains: strings.Split(os.Getenv("TIM_GATE_DOMAINS"), ","), Key: os.Getenv("TIM_GATE_KEY"),
		VPNHost: os.Getenv("TIM_GATE_VPN"), EchoHost: os.Getenv("TIM_ECHO_HOST"), AllowHTTP: os.Getenv("TIM_GATE_ALLOW_HTTP") == "1",
	}
	if err := json.Unmarshal([]byte(os.Getenv("TIM_GATE_WEB")), &c.Web); err != nil {
		return err
	}
	var err error
	if c.Bind, err = gate.LinkAddr(os.Getenv("TIM_GATE_ALIAS")); err != nil {
		return err
	}
	return gate.Run(c)
}
