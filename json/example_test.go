package json_test

import (
	"fmt"
	"time"

	"github.com/luminyra/codec/json"
)

func ExampleMarshal() {
	config := struct {
		Timeout time.Duration `json:"timeout"`
	}{Timeout: 1500 * time.Millisecond}
	data, err := json.Marshal(config)
	if err != nil {
		panic(err)
	}
	fmt.Println(string(data))
	// Output: {"timeout":"1.5s"}
}

func ExampleUnmarshal() {
	var config struct {
		Timeout time.Duration `json:"timeout"`
	}
	if err := json.Unmarshal([]byte(`{"timeout":"1500ms"}`), &config); err != nil {
		panic(err)
	}
	fmt.Println(config.Timeout)
	// Output: 1.5s
}
