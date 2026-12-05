package yaml_test

import (
	"fmt"

	"github.com/luminyra/codec/yaml"
)

func ExampleUnmarshal() {
	var config struct {
		Ports []int `yaml:"ports"`
	}
	if err := yaml.Unmarshal([]byte("ports:\n  - 8080\n  - 8443\n"), &config); err != nil {
		panic(err)
	}
	fmt.Println(config.Ports)
	// Output: [8080 8443]
}

func ExampleMarshal() {
	config := struct {
		Ports []int  `yaml:"ports"`
		Name  string `yaml:"name"`
	}{Ports: []int{8080, 8443}, Name: "api"}
	data, err := yaml.Marshal(config)
	if err != nil {
		panic(err)
	}
	fmt.Print(string(data))
	// Output:
	// "name": "api"
	// "ports":
	//   - 8080
	//   - 8443
}
