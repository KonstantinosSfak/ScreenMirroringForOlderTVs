package main

import (
	"fmt"
	"log"
	"net"

	"github.com/pion/turn/v4"
)

// The TURN relay.
//
// Sometimes the laptop and the TV can't reach each other directly (for example
// the TV is an emulator behind its own little network, or the Wi-Fi hides
// devices from each other). Then the video travels through this relay instead.
// The relay runs on the laptop itself, so it adds almost no delay.
const (
	turnPort = 3478
	turnUser = "beam"
	turnPass = "beam"
)

// startTURN starts the relay on port 3478, for both UDP and TCP.
func startTURN() {
	ip := lanIP()

	udp, err := net.ListenPacket("udp4", fmt.Sprintf("0.0.0.0:%d", turnPort))
	if err != nil {
		log.Fatalf("TURN relay (udp): %v", err)
	}
	tcp, err := net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", turnPort))
	if err != nil {
		log.Fatalf("TURN relay (tcp): %v", err)
	}

	// Each device that uses the relay gets its own port between 50000 and 50199.
	relayPorts := func() turn.RelayAddressGenerator {
		return &turn.RelayAddressGeneratorPortRange{
			RelayAddress: ip,
			Address:      "0.0.0.0",
			MinPort:      50000,
			MaxPort:      50199,
		}
	}

	_, err = turn.NewServer(turn.ServerConfig{
		Realm: "beam",
		// Only devices that know the Beam username and password may use the relay.
		AuthHandler: func(username, realm string, _ net.Addr) ([]byte, bool) {
			if username != turnUser {
				return nil, false
			}
			return turn.GenerateAuthKey(turnUser, realm, turnPass), true
		},
		PacketConnConfigs: []turn.PacketConnConfig{{PacketConn: udp, RelayAddressGenerator: relayPorts()}},
		ListenerConfigs:   []turn.ListenerConfig{{Listener: tcp, RelayAddressGenerator: relayPorts()}},
	})
	if err != nil {
		log.Fatalf("TURN relay: %v", err)
	}
	log.Printf("Relay running on port %d (address %s)", turnPort, ip)
}

// lanIP finds this computer's address on the home network, like 192.168.1.6.
// Nothing is actually sent: "dialing" UDP only asks the system which address
// it would use to go out.
func lanIP() net.IP {
	conn, err := net.Dial("udp4", "1.1.1.1:80")
	if err != nil {
		return net.IPv4(127, 0, 0, 1)
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).IP
}
