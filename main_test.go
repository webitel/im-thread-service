package main

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRun_ExitCode(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want int
	}{
		{name: "command succeeds", args: []string{"im-thread", "help"}, want: 0},
		// Nothing listens on port 1: the migrate command fails to connect.
		{name: "migrate fails", args: []string{"im-thread", "migrate"}, want: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("POSTGRES_DSN", "postgres://test-user@127.0.0.1:1/im_test?sslmode=disable&connect_timeout=2")

			args := os.Args
			os.Args = tt.args

			t.Cleanup(func() { os.Args = args })

			assert.Equal(t, tt.want, run())
		})
	}
}
