package avro_test

import (
	"fmt"

	"github.com/luminyra/codec/avro"
)

func ExampleNew() {
	c, err := avro.New(avro.Config{
		Schema:       `{"type":"record","name":"Order","fields":[{"name":"id","type":"long"}]}`,
		ReaderSchema: `{"type":"record","name":"Order","fields":[{"name":"id","type":"long"},{"name":"currency","type":"string","default":"EUR"}]}`,
	})
	if err != nil {
		panic(err)
	}
	var order struct {
		ID       int64  `avro:"id"`
		Currency string `avro:"currency"`
	}
	// An older producer wrote order ID 27 without a currency.
	if err := c.Unmarshal([]byte{0x36}, &order); err != nil {
		panic(err)
	}
	fmt.Println(order.ID, order.Currency)
	// Output: 27 EUR
}

func ExampleUnion() {
	c, err := avro.New(avro.Config{Schema: `["null","string",{"type":"enum","name":"Status","symbols":["OPEN","CLOSED"]}]`})
	if err != nil {
		panic(err)
	}
	// "OPEN" fits both branches; by its own type it would be a string.
	data, err := c.Marshal(avro.Union{Type: "Status", Value: "OPEN"})
	if err != nil {
		panic(err)
	}
	var got avro.Union
	if err := c.Unmarshal(data, &got); err != nil {
		panic(err)
	}
	fmt.Println(got.Type, got.Value)
	// Output: Status OPEN
}
