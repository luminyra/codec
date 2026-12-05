package toml_test

import (
	"fmt"
	"time"

	"github.com/luminyra/codec/toml"
)

func ExampleMarshal() {
	config := struct {
		Host    string        `toml:"host"`
		Timeout time.Duration `toml:"timeout"`
	}{Host: "localhost", Timeout: 30 * time.Second}
	data, err := toml.Marshal(config)
	if err != nil {
		panic(err)
	}
	fmt.Print(string(data))
	// Output:
	// host = "localhost"
	// timeout = "30s"
}

func ExampleUnmarshal() {
	var config struct {
		Server struct {
			Host string `toml:"host"`
			Port int    `toml:"port"`
		} `toml:"server"`
	}
	config.Server.Port = 8080
	if err := toml.Unmarshal([]byte("[server]\nhost = 'localhost'"), &config); err != nil {
		panic(err)
	}
	fmt.Printf("%s:%d\n", config.Server.Host, config.Server.Port)
	// Output: localhost:8080
}
