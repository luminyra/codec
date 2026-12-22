package csv_test

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/luminyra/codec/csv"
)

func ExampleMarshal() {
	type orderRow struct {
		ID    int64  `csv:"order_id"`
		Item  string `csv:"sku"`
		Units int32  `csv:"units"`
	}
	data, err := csv.Marshal([]orderRow{
		{ID: 101, Item: "tea", Units: 3},
		{ID: 102, Item: "=SUM(A1:A2)", Units: -1},
	})
	if err != nil {
		panic(err)
	}
	fmt.Print(string(data))
	// Output:
	// order_id,sku,units
	// 101,tea,3
	// 102,'=SUM(A1:A2),-1
}

func ExampleNewWriter() {
	type orderRow struct {
		ID    int64  `csv:"order_id"`
		Item  string `csv:"sku"`
		Units int32  `csv:"units"`
	}
	var out bytes.Buffer
	w, err := csv.NewWriter[orderRow](&out, csv.WriterConfig{Comma: '\t'})
	if err != nil {
		panic(err)
	}
	if _, err := w.Write([]orderRow{{101, "tea", 3}, {102, "cup", 1}}); err != nil {
		panic(err)
	}
	if err := w.Close(); err != nil {
		panic(err)
	}

	r, err := csv.NewReader[orderRow](bytes.NewReader(out.Bytes()), csv.ReaderConfig{Comma: '\t'})
	if err != nil {
		panic(err)
	}
	for row, err := range r.All() {
		if err != nil {
			panic(err)
		}
		fmt.Println(row.ID, row.Item, row.Units)
	}
	// Output:
	// 101 tea 3
	// 102 cup 1
}

func ExampleReader_All() {
	type userRow struct {
		ID   int    `csv:"id"`
		Name string `csv:"name"`
	}
	input := "\xEF\xBB\xBFid,name,extra\n1,Alice,ignored\n2,Bob,ignored\n"
	r, err := csv.NewReader[userRow](strings.NewReader(input), csv.ReaderConfig{})
	if err != nil {
		panic(err)
	}
	for row, err := range r.All() {
		if err != nil {
			panic(err)
		}
		fmt.Println(row.ID, row.Name)
	}
	// Output:
	// 1 Alice
	// 2 Bob
}
