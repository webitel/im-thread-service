package dto

import (
	"testing"

	"google.golang.org/grpc/codes"

	"github.com/webitel/webitel-go-kit/pkg/errors"
)

func TestDocument_ValidateURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		url  string
		want codes.Code
	}{
		{"https", "https://example.com/x.pdf", codes.OK},
		{"http", "http://example.com/x.pdf", codes.OK},
		{"upper-case scheme", "HTTPS://example.com/x.pdf", codes.OK},
		{"javascript", "javascript:void(0)", codes.InvalidArgument},
		{"data", "data:text/html,x", codes.InvalidArgument},
		{"file", "file:///etc/passwd", codes.InvalidArgument},
		{"ftp", "ftp://example.com/x.pdf", codes.InvalidArgument},
		{"no scheme", "//example.com/x.pdf", codes.InvalidArgument},
		{"no host", "https:///x.pdf", codes.InvalidArgument},
		{"relative", "/x.pdf", codes.InvalidArgument},
		{"unparsable", "https://example.com/%zz", codes.InvalidArgument},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			for _, id := range []int64{0, 42} {
				doc := &Document{ID: id, URL: tt.url}
				if got := errors.Code(doc.Validate()); got != tt.want {
					t.Errorf("Validate() id %d code = %v, want %v", id, got, tt.want)
				}
			}
		})
	}
}
