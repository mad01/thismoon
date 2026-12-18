package linerange_test

import (
	"bufio"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/linerange"
)

func TestRead(t *testing.T) {
	const four = "one\ntwo\nthree\nfour\n"
	tests := []struct {
		name       string
		content    string
		start, end int
		want       []linerange.Line
		wantTotal  int
	}{
		{
			name:      "whole content when both sides are open",
			content:   "one\ntwo\n",
			want:      []linerange.Line{{Number: 1, Text: "one"}, {Number: 2, Text: "two"}},
			wantTotal: 2,
		},
		{
			name:      "inclusive range in the middle",
			content:   four,
			start:     2,
			end:       3,
			want:      []linerange.Line{{Number: 2, Text: "two"}, {Number: 3, Text: "three"}},
			wantTotal: 4,
		},
		{
			name:      "open end reads to the last line",
			content:   four,
			start:     3,
			want:      []linerange.Line{{Number: 3, Text: "three"}, {Number: 4, Text: "four"}},
			wantTotal: 4,
		},
		{
			name:      "open start reads from the first line",
			content:   four,
			end:       1,
			want:      []linerange.Line{{Number: 1, Text: "one"}},
			wantTotal: 4,
		},
		{
			name:      "end past the last line stops at the last line",
			content:   four,
			start:     4,
			end:       99,
			want:      []linerange.Line{{Number: 4, Text: "four"}},
			wantTotal: 4,
		},
		{
			name:      "start past the last line returns no lines but the count",
			content:   four,
			start:     5,
			wantTotal: 4,
		},
		{
			name:    "empty content has no lines",
			content: "",
		},
		{
			name:      "last line without a newline still counts",
			content:   "one\ntwo",
			start:     2,
			want:      []linerange.Line{{Number: 2, Text: "two"}},
			wantTotal: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, total, err := linerange.Read(strings.NewReader(tt.content), tt.start, tt.end)
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("lines = %+v, want %+v", got, tt.want)
			}
			if total != tt.wantTotal {
				t.Errorf("total = %d, want %d", total, tt.wantTotal)
			}
		})
	}
}

func TestReadLongLines(t *testing.T) {
	t.Run("a line at the limit is read", func(t *testing.T) {
		long := strings.Repeat("x", linerange.MaxLineBytes-1)
		got, total, err := linerange.Read(strings.NewReader(long+"\nshort\n"), 0, 0)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		if total != 2 || len(got) != 2 || got[0].Text != long {
			t.Errorf(
				"total = %d, lines = %d, want both lines with the long one whole",
				total,
				len(got),
			)
		}
	})
	t.Run("a line over the limit fails the read", func(t *testing.T) {
		tooLong := strings.Repeat("x", linerange.MaxLineBytes+1)
		_, _, err := linerange.Read(strings.NewReader(tooLong+"\n"), 0, 0)
		if !errors.Is(err, bufio.ErrTooLong) {
			t.Errorf("err = %v, want bufio.ErrTooLong", err)
		}
	})
}
