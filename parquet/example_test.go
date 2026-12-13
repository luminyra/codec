package parquet_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/luminyra/codec/parquet"
)

func ExampleNewWriter() {
	type orderRow struct {
		ID    int64 `parquet:"order_id"`
		Units int32 `parquet:"units"`
	}
	var file bytes.Buffer
	w, err := parquet.NewWriter[orderRow](&file, parquet.WriterConfig{RowGroupSize: 2})
	if err != nil {
		panic(err)
	}
	if _, err := w.Write([]orderRow{{101, 3}, {102, 1}}); err != nil {
		panic(err)
	}
	if err := w.Close(); err != nil {
		panic(err)
	}

	r, err := parquet.NewReader[orderRow](bytes.NewReader(file.Bytes()), int64(file.Len()))
	if err != nil {
		panic(err)
	}
	defer r.Close()
	batch := make([]orderRow, 1)
	for {
		n, err := r.Read(batch)
		for _, row := range batch[:n] {
			fmt.Println(row.ID, row.Units)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			panic(err)
		}
	}
	// Output:
	// 101 3
	// 102 1
}

func ExampleReader_All() {
	type orderRow struct {
		ID    int64 `parquet:"order_id"`
		Units int32 `parquet:"units"`
	}
	file, err := parquet.Codec.Marshal([]orderRow{{101, 3}, {102, 1}})
	if err != nil {
		panic(err)
	}
	r, err := parquet.NewReader[orderRow](bytes.NewReader(file), int64(len(file)))
	if err != nil {
		panic(err)
	}
	for row, err := range r.All() {
		if err != nil {
			panic(err)
		}
		fmt.Println(row.ID, row.Units)
	}
	// Output:
	// 101 3
	// 102 1
}
