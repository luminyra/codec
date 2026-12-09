package parquet

import "bytes"

// Layout returns the rows of each row group and the compression codec ID of
// each column chunk, for tests that inspect files.
func Layout(data []byte) (rows []int64, codecs []int32, err error) {
	meta, err := readFooter(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, nil, err
	}
	for _, g := range meta.list(4) {
		group := g.(tstruct)
		rows = append(rows, group.i64(3))
		for _, c := range group.list(1) {
			codecs = append(codecs, c.(tstruct).sub(3).i32(4))
		}
	}
	return rows, codecs, nil
}
