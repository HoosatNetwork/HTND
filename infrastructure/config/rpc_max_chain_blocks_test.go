package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jessevdk/go-flags"
)

// TestRPCMaxChainBlocksFlag pins the default of --rpc-max-chain-blocks, that 0 and other values are
// read from the command line and from the configuration file, and that a negative value is refused.
func TestRPCMaxChainBlocksFlag(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		ini     string
		want    uint64
		wantErr bool
	}{
		{name: "default", want: 10_000},
		{name: "no maximum", args: []string{"--rpc-max-chain-blocks=0"}, want: 0},
		{name: "lower", args: []string{"--rpc-max-chain-blocks=500"}, want: 500},
		{name: "higher", args: []string{"--rpc-max-chain-blocks=100000"}, want: 100_000},
		{name: "negative", args: []string{"--rpc-max-chain-blocks=-1"}, wantErr: true},
		{name: "not a number", args: []string{"--rpc-max-chain-blocks=many"}, wantErr: true},
		{name: "ini file", ini: "[Application Options]\nrpc-max-chain-blocks=250\n", want: 250},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfgFlags := defaultFlags()
			parser := newConfigParser(cfgFlags, flags.None)
			var err error
			if test.ini != "" {
				path := filepath.Join(t.TempDir(), "htnd.conf")
				if err := os.WriteFile(path, []byte(test.ini), 0o600); err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
				err = flags.NewIniParser(parser).ParseFile(path)
			} else {
				_, err = parser.ParseArgs(test.args)
			}
			if (err != nil) != test.wantErr {
				t.Fatalf("error = %v, want an error: %t", err, test.wantErr)
			}
			if !test.wantErr && cfgFlags.RPCMaxChainBlocks != test.want {
				t.Fatalf("RPCMaxChainBlocks = %d, want %d", cfgFlags.RPCMaxChainBlocks, test.want)
			}
		})
	}
}
