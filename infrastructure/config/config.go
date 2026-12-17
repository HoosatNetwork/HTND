// Copyright (c) 2013-2017 The btcsuite developers
// Use of this source code is governed by an ISC
// license that can be found in the LICENSE file.

package config

import (
	// _ "embed" is necessary for the go:embed feature.
	_ "embed"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/HoosatNetwork/HTND/v2/domain/consensus/model/externalapi"
	"github.com/HoosatNetwork/HTND/v2/domain/dagconfig"
	"github.com/HoosatNetwork/HTND/v2/infrastructure/logger"
	"github.com/HoosatNetwork/HTND/v2/util"
	"github.com/HoosatNetwork/HTND/v2/util/network"
	"github.com/HoosatNetwork/HTND/v2/util/profiling"
	"github.com/HoosatNetwork/HTND/v2/version"
	"github.com/btcsuite/go-socks/socks"
	"github.com/jessevdk/go-flags"
	"github.com/pkg/errors"
)

// Bool is a custom boolean type that can parse string values like "true", "false", "1", "0", etc.
// This allows boolean flags to be set to false via command line (e.g., --flag=false or --flag false)
type Bool bool

// RPCAllowIPList records both the configured value and whether the option was specified.
type RPCAllowIPList struct {
	Value string
	Set   bool
}

// UnmarshalFlag implements flags.Unmarshaler and preserves explicit empty values.
func (l *RPCAllowIPList) UnmarshalFlag(value string) error {
	l.Value = value
	l.Set = true
	return nil
}

// UnmarshalFlag implements the flags.Unmarshaler interface for Bool
func (b *Bool) UnmarshalFlag(value string) error {
	// Handle empty string (flag present without value, e.g., --autoupdate)
	if value == "" {
		*b = true
		return nil
	}

	// Parse the string value
	switch strings.ToLower(value) {
	case "true", "1", "yes", "y", "on":
		*b = true
	case "false", "0", "no", "n", "off":
		*b = false
	default:
		// If the value is not recognized, treat presence as true
		// This maintains backward compatibility with --flag (no value)
		*b = true
	}
	return nil
}

// MinProtocolVersion and MaxProtocolVersion bound the p2p protocol versions the node accepts, for peers and for
// --protocol-version.
const (
	MinProtocolVersion = 11
	MaxProtocolVersion = 11
)

const (
	defaultConfigFilename      = "htnd.conf"
	defaultLogLevel            = "info"
	defaultLogDirname          = "logs"
	defaultLogFilename         = "htnd.log"
	defaultErrLogFilename      = "htnd_err.log"
	defaultTargetOutboundPeers = 8
	defaultMaxInboundPeers     = 500
	defaultBanDuration         = time.Hour * 24
	defaultBanThreshold        = 100
	// DefaultConnectTimeout is the default connection timeout when dialing
	DefaultConnectTimeout = time.Second * 30
	// DefaultMaxRPCClients is the default max number of RPC clients
	DefaultMaxRPCClients         = 500
	defaultMaxRPCWebsockets      = 250
	defaultMaxRPCConcurrentReqs  = 10000
	defaultBlockMaxMass          = 10_000_000
	blockMaxMassMin              = 1000
	blockMaxMassMax              = 10_000_000
	defaultMinRelayTxFee         = 1e-5 // 1 sompi per byte
	defaultMaxOrphanTransactions = 100
	// defaultInputMinAgeDAA matches the mempool's and htnwallet's default.
	defaultInputMinAgeDAA = 1000
	// DefaultMaxOrphanTxSize is the default maximum size for an orphan transaction
	DefaultMaxOrphanTxSize        = 100_000
	defaultSigCacheMaxSize        = 100_000
	defaultProtocolVersion        = 11
	defaultIBDTimeout             = 480 * time.Minute
	defaultNearlySyncedIBDTimeout = 10 * time.Minute
	defaultDisableIBDTimeout      = false
	defaultIBDDequeueTimeout      = 5 * time.Minute
	defaultUTXODefaultMaxLimit    = 0
	defaultRPCMaxChainBlocks      = 10_000
	defaultMinHeadersPerSecond    = 5
	defaultMinBlocksPerSecond     = 5
)

var (
	// DefaultAppDir is the default home directory for htnd.
	DefaultAppDir = util.AppDir("htnd", false)

	defaultConfigFile  = filepath.Join(DefaultAppDir, defaultConfigFilename)
	defaultDataDir     = DefaultAppDir
	defaultRPCKeyFile  = filepath.Join(DefaultAppDir, "rpc.key")
	defaultRPCCertFile = filepath.Join(DefaultAppDir, "rpc.cert")
)

//go:embed sample-htnd.conf
var sampleConfig string

// RunServiceCommand is only set to a real function on Windows. It is used
// to parse and execute service commands specified via the -s flag.
var RunServiceCommand func(string) error

// Flags defines the configuration options for htnd.
//
// See loadConfig for details on the configuration load process.
type Flags struct {
	ShowVersion                     bool           `short:"V" long:"version" description:"Display version information and exit"`
	ConfigFile                      string         `short:"C" long:"configfile" description:"Path to configuration file"`
	AppDir                          string         `short:"b" long:"appdir" description:"Directory to store data"`
	LogDir                          string         `long:"logdir" description:"Directory to log output."`
	AddPeers                        []string       `short:"a" long:"addpeer" description:"Add a peer to connect with at startup"`
	ConnectPeers                    []string       `long:"connect" description:"Connect only to the specified peers at startup"`
	DisableListen                   bool           `long:"nolisten" description:"Disable listening for incoming connections -- NOTE: Listening is automatically disabled if the --connect or --proxy options are used without also specifying listen interfaces via --listen"`
	Listeners                       []string       `long:"listen" description:"Add an interface/port to listen for connections (default all interfaces port: 42421, testnet: 42423)"`
	TargetOutboundPeers             int            `long:"outpeers" description:"Target number of outbound peers"`
	MaxInboundPeers                 int            `long:"maxinpeers" description:"Max number of inbound peers (0 accepts no inbound P2P connections)"`
	EnableBanning                   bool           `long:"enablebanning" description:"Enable banning of misbehaving peers"`
	BanDuration                     time.Duration  `long:"banduration" description:"How long to ban misbehaving peers. Valid time units are {s, m, h}. Minimum 1 second"`
	BanThreshold                    uint32         `long:"banthreshold" description:"Maximum allowed ban score before disconnecting and banning misbehaving peers."`
	Whitelists                      []string       `long:"whitelist" description:"Add an IP network or IP that will not be banned. (eg. 192.168.1.0/24 or ::1)"`
	RPCListeners                    []string       `long:"rpclisten" description:"Add an interface/port to listen for RPC connections (default: loopback only, port 42420, testnet: 42422). RPC has no authentication; use 127.0.0.1 unless a firewall restricts access"`
	RPCAllowIPs                     RPCAllowIPList `long:"rpcallowip" description:"Comma-separated IPs (IPv4 /32, IPv6 /128) or CIDRs allowed for RPC; opens 0.0.0.0 and, for IPv6 entries, [::]"`
	RPCCert                         string         `long:"rpccert" description:"File containing the certificate file"`
	RPCKey                          string         `long:"rpckey" description:"File containing the certificate key"`
	RPCMaxClients                   int            `long:"rpcmaxclients" description:"Max number of RPC clients for standard connections"`
	RPCMaxWebsockets                int            `long:"rpcmaxwebsockets" description:"Max number of RPC websocket connections"`
	RPCMaxConcurrentReqs            int            `long:"rpcmaxconcurrentreqs" description:"Max number of concurrent RPC requests that may be processed concurrently"`
	DisableRPC                      bool           `long:"norpc" description:"Disable built-in RPC server"`
	SafeRPC                         bool           `long:"saferpc" description:"Disable RPC commands which affect the state of the node"`
	DisableDNSSeed                  bool           `long:"nodnsseed" description:"Disable DNS seeding for peers"`
	DNSSeed                         string         `long:"dnsseed" description:"Override DNS seeds with specified hostname (Only 1 hostname allowed)"`
	GRPCSeed                        string         `long:"grpcseed" description:"Hostname of gRPC server for seeding peers"`
	ExternalIPs                     []string       `long:"externalip" description:"Add an ip to the list of local addresses we claim to listen on to peers"`
	Proxy                           string         `long:"proxy" description:"Connect via SOCKS5 proxy (eg. 127.0.0.1:9050)"`
	DisallowLoopbackP2PConnections  bool           `long:"disallow-loopback-p2p" description:"Disallow outbound P2P connections to loopback addresses (127.0.0.1/::1/localhost). Useful to avoid accidental self-connections."`
	ProxyUser                       string         `long:"proxyuser" description:"Username for proxy server"`
	ProxyPass                       string         `long:"proxypass" default-mask:"-" description:"Password for proxy server"`
	DbType                          string         `long:"dbtype" description:"Database backend to use for the Block DAG"`
	Profile                         string         `long:"profile" description:"Enable HTTP profiling on the given port (all interfaces) or host:port, e.g. 127.0.0.1:6061 -- NOTE port must be between 1024 and 65535"`
	LogLevel                        string         `short:"d" long:"loglevel" description:"Logging level for all subsystems {trace, debug, info, warn, error, critical} -- You may also specify <subsystem>=<level>,<subsystem2>=<level>,... to set the log level for individual subsystems -- Use show to list available subsystems"`
	Upnp                            bool           `long:"upnp" description:"Use UPnP to map our listening port outside of NAT"`
	MinRelayTxFee                   float64        `long:"minrelaytxfee" description:"The minimum transaction fee in HTN/kB to be considered a non-zero fee."`
	MaxOrphanTxs                    uint64         `long:"maxorphantx" description:"Max number of orphan transactions to keep in memory"`
	BlockMaxMass                    uint64         `long:"blockmaxmass" description:"Maximum transaction mass to be used when creating a block"`
	UserAgentComments               []string       `long:"uacomment" description:"Comment to add to the user agent -- See BIP 14 for more information."`
	ForceSameVersion                bool           `long:"force-same-version" description:"Disconnect peers whose advertised HTND version does not exactly match this node's version"`
	NoPeerBloomFilters              bool           `long:"nopeerbloomfilters" description:"Disable bloom filtering support"`
	SigCacheMaxSize                 uint           `long:"sigcachemaxsize" description:"The maximum number of entries in the signature verification cache"`
	BlocksOnly                      bool           `long:"blocksonly" description:"Do not accept transactions from remote peers."`
	RelayNonStd                     bool           `long:"relaynonstd" description:"Relay non-standard transactions regardless of the default settings for the active network."`
	RejectNonStd                    bool           `long:"rejectnonstd" description:"Reject non-standard transactions regardless of the default settings for the active network."`
	ResetDatabase                   bool           `long:"reset-db" description:"Reset database before starting node. It's needed when switching between subnetworks."`
	UTXOIndex                       bool           `long:"utxoindex" description:"Enable the UTXO index"`
	IsArchivalNode                  bool           `long:"archival" description:"Run as an archival node: don't delete old block data when moving the pruning point. (Warning: heavy disk usage)'"`
	DataRetentionHours              uint64         `long:"data-retention-hours" description:"Minimum number of hours of chain data to keep before allowing pruning deletion. 0 (default) uses standard pruning depth rules with no additional time-based retention. (Warning: Setting a high value may significantly increase disk usage.)"`
	PruningIntervalHours            uint64         `long:"pruning-interval-hours" description:"Minimum number of hours post pruning point movement that the UTXO recalculation will be triggered, alongside the block deletion. 0 (default) prunes at every pruning point update using standard rules."`
	DeletionDepth                   uint64         `long:"deletion-depth" hidden:"true" description:"The depth at which pruning deletes blocks, multiplies pruning depth. Defaults to 0, which uses the configured pruning depth. (Warning: Setting a custom depth may significantly increase disk usage.)"`
	AllowSubmitBlockWhenNotSynced   bool           `long:"allow-submit-block-when-not-synced" hidden:"true" description:"Allow the node to accept blocks from RPC while not synced (this flag is mainly used for testing)"`
	EnableSanityCheckPruningUTXOSet bool           `long:"enable-sanity-check-pruning-utxo" hidden:"true" description:"When moving the pruning point - check that the utxo set matches the utxo commitment"`
	EnableUTXODebugDiagnostics      bool           `long:"enable-utxo-debug-diagnostics" hidden:"true" description:"At startup, run the expensive [UTXO-DEBUG] pruning-point/virtual-UTXO-set self-consistency checks and root-disqualification bisection (each pass can take 15-20+ minutes on a mature chain). Off by default - only for actively investigating a UTXO commitment mismatch."`
	MuHashJournal                   string         `long:"muhash-journal" hidden:"true" description:"Append a JSONL record of every element added to or removed from each block's UTXO multiset (MuHash) to this file, for analyzing UTXO commitment mismatches with cmd/muhashjournal. Also records block templates, so run it on the miner too. Off by default."`
	RepairBlockStatuses             bool           `long:"repair-block-statuses" hidden:"true" description:"At startup, re-mark every block that is neither invalid nor header-only as UTXO-valid, to recover a node that has disqualified its whole chain. Walks every block in the store before the node starts serving RPC, so on a mature or archival node it delays startup by a long time. Off by default - ask for it when recovering."`
	RepairMissingMultisets          bool           `long:"repair-missing-multisets" hidden:"true" description:"At startup, re-mark for verification any UTXO-valid block reachable from a virtual tip that has no stored multiset (a state --repair-block-statuses, or a similar incident, can leave behind), so the normal resolve path re-derives it. Fixes a node stuck unable to build any further block template with 'Multiset <hash> does not exist in db'. Off by default - ask for it when recovering, do not leave it on every boot."`
	EnableAutoExodusExportOnPruning bool           `long:"enable-auto-exodus-export-on-pruning" hidden:"true" description:"After each pruning point movement, asynchronously export an acceptance-data Exodus bundle and log its header commitment comparison. Off by default."`
	AutoExodusExportDir             string         `long:"auto-exodus-export-dir" hidden:"true" description:"Directory for automatic Exodus exports (default: <appdir>/exodus-auto-export)"`
	ProtocolVersion                 uint32         `long:"protocol-version" hidden:"true" description:"Use non default p2p protocol version"`
	PruningDiagnostics              bool           `long:"pruning-diagnostics" description:"Log pruning consensus-lock holds and journal/history deletion phase durations"`
	PrepareDowngrade                bool           `long:"prepare-downgrade" description:"Prepare the database for an older release, then exit without starting the node: finish and check any unfinished pruning point UTXO update, run every pending history deletion job to its end, write the exact block count in the older release's form, and remove the pruning point UTXO journal. Run it with the node stopped, before installing the older release"`
	ShutdownOnDisqualifiedStreak    bool           `long:"shutdown-on-disqualified-streak" description:"Stop the process instead of repairing disqualified tip chains after a consecutive streak"`

	// Compound transaction rate limiting flags
	MaxCompoundTxPerMinute    uint64 `long:"max-compound-tx-per-minute" description:"Maximum compound transactions per address per minute" default:"10"`
	CompoundTxRateLimitWindow uint64 `long:"compound-tx-ratelimit-window" description:"Rate limit window in minutes" default:"1"`
	CompoundTxInputsThreshold uint64 `long:"compound-tx-inputs-threshold" description:"Minimum inputs to consider transaction as compound" default:"21"`

	// Mempool policy: see mempool.checkInputMinAge.
	InputMinAgeDAA            uint64  `long:"input-min-age-daa" description:"Refuse to accept or relay transactions with an input younger than this many DAA score units (counted after coinbase maturity for coinbase outputs), or spending outputs of unconfirmed transactions (0 = consensus rules only)" default:"1000"`
	CoinbaseReorgSafetyMargin *uint64 `long:"coinbase-reorg-safety-margin" hidden:"true" description:"Deprecated alias of --input-min-age-daa; when given, it overrides it"`

	// Wallet freezing flags
	FrozenAddresses []string `long:"freeze-address" description:"Address to freeze (can be specified multiple times)"`

	UTXODefaultMaxLimit uint32 `long:"utxo-default-max-limit" description:"Default max limit for UTXO pull requests"`

	DisableIBDTimeout      bool          `long:"disable-ibd-timeout" description:"Disable IBD timeout"`
	NearlySyncedIBDTimeout time.Duration `long:"nearly-synced-ibd-timeout" description:"Maximum time to allow IBD to run when the node is nearly synced before disconnecting the peer and trying another"`
	IBDTimeout             time.Duration `long:"ibd-timeout" description:"Maximum time to allow IBD to run before disconnecting the peer and trying another"`
	IBDDequeueTimeout      time.Duration `long:"ibd-dequeue-timeout" description:"Maximum time to wait for a block to be dequeued during IBD before disconnecting the peer and trying another"`
	MinHeadersPerSecond    int           `long:"min-headers-per-second" description:"Minimum headers per second required from IBD peer before disconnecting"`
	MinBlocksPerSecond     int           `long:"min-blocks-per-second" description:"Minimum blocks per second required from IBD peer before disconnecting"`

	UseHoohashCLibrary bool `long:"use-hoohash-c-library" description:"Use the hoohash C library for calculating ProofOfWorkValue for block versions >= 5"`

	PastMedianTimeValidationTolerance int `long:"past-median-time-validation-tolerance" description:"Tolerance in milliseconds for past median time validation" default:"2000"`

	// Auto-update configuration
	AutoUpdateEnabled       Bool          `long:"autoupdate" description:"Enable automatic updates from GitHub releases (opt-in, disabled by default)"`
	AutoUpdateCheckInterval time.Duration `long:"autoupdate-interval" description:"Interval between update checks (e.g., 24h, 72h)" default:"24h"`
	AutoUpdateChannel       string        `long:"autoupdate-channel" description:"Update channel: stable, beta, or all" default:"stable"`
	AutoUpdateDownload      Bool          `long:"autoupdate-download" description:"Automatically download available updates (opt-in, disabled by default)"`
	AutoUpdateInstall       Bool          `long:"autoupdate-install" description:"Automatically install downloaded updates (requires autoupdate-download) (opt-in, disabled by default)"`
	AutoReportIssues        Bool          `long:"autoreport-issues" description:"Automatically report issues to GitHub (opt-in, disabled by default)"`
	// HTN-162: an update is installed only if its checksum appears in a list signed by this key.
	// No key is built in, so auto-install refuses to run until one is set here.
	// HTN-166: 0 means the built-in default. The defaults are deliberately unchanged - a P2P
	// ceiling that is too low rejects legitimate large IBD messages and partitions this node - so
	// these exist for an operator who has measured their own traffic, particularly one exposing RPC
	// beyond localhost.
	P2PMaxMessageSize int `long:"p2p-max-message-size" description:"Maximum P2P message size in bytes (0 = built-in default, 4GiB). Lowering this bounds what an unauthenticated peer can make this node buffer, but a value below the largest legitimate message will reject honest peers and stall IBD"`
	RPCMaxMessageSize int `long:"rpc-max-message-size" description:"Maximum RPC message size in bytes (0 = built-in default, 1GiB). Lower this when RPC is reachable beyond localhost"`
	// The selected parent chain is read under the consensus lock, so the node bounds how much of it one
	// request reads. The answer holds the lowest added chain blocks; a client asks for the rest from the last one.
	RPCMaxChainBlocks uint64 `long:"rpc-max-chain-blocks" description:"Maximum number of added chain blocks in one GetVirtualSelectedParentChainFromBlock response; a start block further than this off the selected parent chain is refused (0 = no maximum)"`
	EnableRPCStats    bool   `long:"enable-rpc-stats" description:"Log RPC request rates, top client addresses and top methods once a minute"`

	AutoUpdatePublicKey       string `long:"autoupdate-public-key" description:"Hex-encoded ed25519 public key that release checksum lists are signed with. Required for automatic installs"`
	AutoUpdateAllowUnverified Bool   `long:"autoupdate-allow-unverified" description:"Install updates without verifying their signature. Unsafe: anyone able to serve a release asset can then run code as this node's user"`

	NetworkFlags
	ServiceOptions *ServiceOptions
}

// Config defines the configuration options for htnd.
//
// See loadConfig for details on the configuration load process.
type Config struct {
	*Flags
	Lookup         func(string) ([]net.IP, error)
	Dial           func(string, string, time.Duration) (net.Conn, error)
	MiningAddrs    []util.Address
	MinRelayTxFee  util.Amount
	Whitelists     []*net.IPNet
	RPCAllowIPNets []*net.IPNet
	SubnetworkID   *externalapi.DomainSubnetworkID // nil in full nodes
}

// ServiceOptions defines the configuration options for the daemon as a service on
// Windows.
type ServiceOptions struct {
	ServiceCommand string `short:"s" long:"service" description:"Service command {install, remove, start, stop}"`
}

// cleanAndExpandPath expands environment variables and leading ~ in the
// passed path, cleans the result, and returns it.
func cleanAndExpandPath(path string) string {
	// Expand initial ~ to OS specific home directory.
	if strings.HasPrefix(path, "~") {
		homeDir := filepath.Dir(DefaultAppDir)
		path = strings.Replace(path, "~", homeDir, 1)
	}

	// NOTE: The os.ExpandEnv doesn't work with Windows-style %VARIABLE%,
	// but they variables can still be expanded via POSIX-style $VARIABLE.
	return filepath.Clean(os.ExpandEnv(path))
}

// newConfigParser returns a new command line flags parser.
func newConfigParser(cfgFlags *Flags, options flags.Options) *flags.Parser {
	parser := flags.NewParser(cfgFlags, options)
	if runtime.GOOS == "windows" {
		_, _ = parser.AddGroup("Service Options", "Service Options", cfgFlags.ServiceOptions)
	}
	return parser
}

func defaultFlags() *Flags {
	return &Flags{
		ConfigFile:                        defaultConfigFile,
		LogLevel:                          defaultLogLevel,
		TargetOutboundPeers:               defaultTargetOutboundPeers,
		MaxInboundPeers:                   defaultMaxInboundPeers,
		BanDuration:                       defaultBanDuration,
		BanThreshold:                      defaultBanThreshold,
		RPCMaxClients:                     DefaultMaxRPCClients,
		RPCMaxWebsockets:                  defaultMaxRPCWebsockets,
		RPCMaxConcurrentReqs:              defaultMaxRPCConcurrentReqs,
		AppDir:                            defaultDataDir,
		RPCKey:                            defaultRPCKeyFile,
		RPCCert:                           defaultRPCCertFile,
		BlockMaxMass:                      defaultBlockMaxMass,
		MaxOrphanTxs:                      defaultMaxOrphanTransactions,
		SigCacheMaxSize:                   defaultSigCacheMaxSize,
		MinRelayTxFee:                     defaultMinRelayTxFee,
		InputMinAgeDAA:                    defaultInputMinAgeDAA,
		ServiceOptions:                    &ServiceOptions{},
		ProtocolVersion:                   defaultProtocolVersion,
		DisableIBDTimeout:                 defaultDisableIBDTimeout,
		NearlySyncedIBDTimeout:            defaultNearlySyncedIBDTimeout,
		IBDTimeout:                        defaultIBDTimeout,
		IBDDequeueTimeout:                 defaultIBDDequeueTimeout,
		MinHeadersPerSecond:               defaultMinHeadersPerSecond,
		MinBlocksPerSecond:                defaultMinBlocksPerSecond,
		UTXODefaultMaxLimit:               defaultUTXODefaultMaxLimit,
		RPCMaxChainBlocks:                 defaultRPCMaxChainBlocks,
		DisallowLoopbackP2PConnections:    false,
		UseHoohashCLibrary:                runtime.GOOS == "linux" && runtime.GOARCH == "arm64",
		PastMedianTimeValidationTolerance: 2000,
		AutoUpdateEnabled:                 false,
		AutoUpdateCheckInterval:           24 * time.Hour,
		AutoUpdateChannel:                 "stable",
		AutoUpdateDownload:                false,
		AutoUpdateInstall:                 false,
		AutoReportIssues:                  false,
		AutoUpdatePublicKey:               "",
		AutoUpdateAllowUnverified:         false,
		EnableRPCStats:                    false,
	}
}

// DefaultConfig returns the default htnd configuration
func DefaultConfig() *Config {
	config := &Config{Flags: defaultFlags()}
	config.NetworkFlags.ActiveNetParams = &dagconfig.MainnetParams
	return config
}

// validateProtocolVersion rejects a protocol version the node does not accept. Left unchecked, every handshake fails:
// it used to panic and stop the node, and since a failed handshake only drops the peer, the node would run with no peers.
func validateProtocolVersion(protocolVersion uint32) error {
	if protocolVersion < MinProtocolVersion || protocolVersion > MaxProtocolVersion {
		return errors.Errorf("The protocol-version option must be in between %d and %d -- parsed [%d]",
			MinProtocolVersion, MaxProtocolVersion, protocolVersion)
	}
	return nil
}

// LoadConfig initializes and parses the config using a config file and command
// line options.
//
// The configuration proceeds as follows:
//  1. Start with a default config with sane settings
//  2. Pre-parse the command line to check for an alternative config file
//  3. Load configuration file overwriting defaults with any specified options
//  4. Parse CLI options and overwrite/add any specified options
//
// The above results in htnd functioning properly without any config settings
// while still allowing the user to override settings with config files and
// command line options. Command line options always take precedence.
// minRelayTxFeeIsValid reports whether --minrelaytxfee, as given and as converted, is usable. util.Amount is
// unsigned: util.NewAmount rejects only NaN and infinities and converts a negative fee into a huge amount, so
// checking the converted amount - the old check refused only zero - cannot catch a negative flag. A positive
// flag too small to be a whole sompi converts to zero and is refused as well.
func minRelayTxFeeIsValid(flag float64, fee util.Amount) bool {
	return flag > 0 && fee > 0
}

func parseRPCAllowIPNetworks(value string) ([]*net.IPNet, error) {
	entries := strings.Split(value, ",")
	networks := make([]*net.IPNet, 0, len(entries))
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, errors.New("RPC allowlist entries must not be empty")
		}

		if _, ipNet, err := net.ParseCIDR(entry); err == nil {
			networks = append(networks, ipNet)
			continue
		}

		ip := net.ParseIP(entry)
		if ip == nil {
			return nil, errors.Errorf("invalid RPC allowlist entry %q: expected an IP address or CIDR", entry)
		}
		bits := net.IPv6len * 8
		if ip.To4() != nil {
			ip = ip.To4()
			bits = net.IPv4len * 8
		}
		networks = append(networks, &net.IPNet{
			IP:   ip,
			Mask: net.CIDRMask(bits, bits),
		})
	}
	return networks, nil
}

func ensureRPCListener(listeners []string, host, port string) []string {
	for i, address := range listeners {
		address, err := network.NormalizeAddress(address, port)
		if err != nil {
			continue
		}
		listenerHost, listenerPort, err := net.SplitHostPort(address)
		if err != nil || listenerPort != port {
			continue
		}
		if listenerHost == host {
			return listeners
		}
		if listenerHost == "" && host == "0.0.0.0" {
			listeners[i] = net.JoinHostPort(host, port)
			return listeners
		}
		if listenerHost == "::" && host == "::1" {
			return listeners
		}
	}
	return append(listeners, net.JoinHostPort(host, port))
}

func rpcListenersWithAllowlist(listeners []string, rpcPort string, allowIPv6 bool) []string {
	listeners = ensureRPCListener(listeners, "0.0.0.0", rpcPort)
	if allowIPv6 {
		return ensureRPCListener(listeners, "::", rpcPort)
	}

	ipv6Loopback := net.JoinHostPort("::1", rpcPort)
	for _, address := range listeners {
		normalizedAddress, err := network.NormalizeAddress(address, rpcPort)
		if err != nil {
			continue
		}
		host, port, err := net.SplitHostPort(normalizedAddress)
		if err == nil && port == rpcPort && host == "::" {
			return listeners
		}
	}
	if listener, err := net.Listen("tcp6", ipv6Loopback); err == nil {
		_ = listener.Close()
		listeners = ensureRPCListener(listeners, "::1", rpcPort)
	}
	return listeners
}

func LoadConfig() (*Config, error) {
	cfgFlags := defaultFlags()

	// Pre-parse the command line options to see if an alternative config
	// file or the version flag was specified. Any errors aside from the
	// help message error can be ignored here since they will be caught by
	// the final parse below.
	preCfg := cfgFlags
	preParser := newConfigParser(preCfg, flags.HelpFlag)
	_, err := preParser.Parse()
	if err != nil {
		var flagsErr *flags.Error
		if ok := errors.As(err, &flagsErr); ok && flagsErr.Type == flags.ErrHelp {
			return nil, err
		}
	}

	appName := filepath.Base(os.Args[0])
	appName = strings.TrimSuffix(appName, filepath.Ext(appName))
	usageMessage := fmt.Sprintf("Use %s -h to show usage", appName)

	// Show the version and exit if the version flag was specified.
	if preCfg.ShowVersion {
		fmt.Println(appName, "version", version.Version())
		os.Exit(0)
	}

	// Load additional config from file.
	var configFileError error
	parser := newConfigParser(cfgFlags, flags.Default)
	cfg := &Config{
		Flags: cfgFlags,
	}
	if !preCfg.Simnet || preCfg.ConfigFile != defaultConfigFile {
		if _, err := os.Stat(preCfg.ConfigFile); os.IsNotExist(err) {
			err := createDefaultConfigFile(preCfg.ConfigFile)
			if err != nil {
				return nil, errors.Wrap(err, fmt.Sprintf("Error creating a default config file, %s", preCfg.ConfigFile))
			}
		}

		err := flags.NewIniParser(parser).ParseFile(preCfg.ConfigFile)
		if err != nil {
			if pErr := &(os.PathError{}); !errors.As(err, &pErr) {
				return nil, errors.Wrapf(err, "Error parsing config file: %s\n\n%s", err, usageMessage)
			}
			configFileError = err
		}
	}

	// Parse command line options again to ensure they take precedence.
	_, err = parser.Parse()
	if err != nil {
		var flagsErr *flags.Error
		if ok := errors.As(err, &flagsErr); !ok || flagsErr.Type != flags.ErrHelp {
			return nil, errors.Wrapf(err, "Error parsing command line arguments: %s\n\n%s", err, usageMessage)
		}
		return nil, err
	}

	// Create the home directory if it doesn't already exist.
	funcName := "loadConfig"
	err = os.MkdirAll(DefaultAppDir, 0o700)
	if err != nil {
		// Show a nicer error message if it's because a symlink is
		// linked to a directory that does not exist (probably because
		// it's not mounted).
		var e *os.PathError
		if ok := errors.As(err, &e); ok && os.IsExist(err) {
			if link, lerr := os.Readlink(e.Path); lerr == nil {
				str := "is symlink %s -> %s mounted?"
				err = errors.Errorf(str, e.Path, link)
			}
		}

		str := "%s: Failed to create home directory: %s"
		err := errors.Errorf(str, funcName, err)
		return nil, err
	}

	err = cfg.ResolveNetwork(parser)
	if err != nil {
		return nil, err
	}

	if cfg.RPCAllowIPs.Set {
		cfg.RPCAllowIPNets, err = parseRPCAllowIPNetworks(cfg.RPCAllowIPs.Value)
		if err != nil {
			return nil, errors.Wrap(err, "invalid --rpcallowip")
		}
	}

	// Set the default policy for relaying non-standard transactions
	// according to the default of the active network. The set
	// configuration value takes precedence over the default value for the
	// selected network.
	relayNonStd := cfg.NetParams().RelayNonStdTxs
	switch {
	case cfg.RelayNonStd && cfg.RejectNonStd:
		str := "%s: rejectnonstd and relaynonstd cannot be used " +
			"together -- choose only one"
		err := errors.Errorf(str, funcName)
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	case cfg.RejectNonStd:
		relayNonStd = false
	case cfg.RelayNonStd:
		relayNonStd = true
	}
	cfg.RelayNonStd = relayNonStd

	if cfg.IsArchivalNode && cfg.DataRetentionHours > 0 {
		str := "%s: archival and data-retention-hours cannot be used " +
			"together -- archival mode already keeps all data"
		err := errors.Errorf(str, funcName)
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	}

	if cfg.IsArchivalNode && cfg.PruningIntervalHours > 0 {
		str := "%s: archival and pruning-interval-hours cannot be used " +
			"together -- archival mode does not prune"
		err := errors.Errorf(str, funcName)
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	}

	cfg.AppDir = cleanAndExpandPath(cfg.AppDir)
	// Append the network type to the app directory so it is "namespaced"
	// per network.
	// All data is specific to a network, so namespacing the data directory
	// means each individual piece of serialized data does not have to
	// worry about changing names per network and such.
	cfg.AppDir = filepath.Join(cfg.AppDir, cfg.NetParams().Name)
	if cfg.AutoExodusExportDir == "" {
		cfg.AutoExodusExportDir = filepath.Join(cfg.AppDir, "exodus-auto-export")
	}
	cfg.AutoExodusExportDir = cleanAndExpandPath(cfg.AutoExodusExportDir)

	// Logs directory is usually under the home directory, unless otherwise specified
	if cfg.LogDir == "" {
		cfg.LogDir = filepath.Join(cfg.AppDir, defaultLogDirname)
	}
	cfg.LogDir = cleanAndExpandPath(cfg.LogDir)

	// Special show command to list supported subsystems and exit.
	if cfg.LogLevel == "show" {
		fmt.Println("Supported subsystems", logger.SupportedSubsystems())
		os.Exit(0)
	}

	// Initialize log rotation. After log rotation has been initialized, the
	// logger variables may be used.
	logger.InitLog(filepath.Join(cfg.LogDir, defaultLogFilename), filepath.Join(cfg.LogDir, defaultErrLogFilename))

	// Parse, validate, and set debug log level(s).
	if err := logger.ParseAndSetLogLevels(cfg.LogLevel); err != nil {
		err := errors.Errorf("%s: %s", funcName, err.Error())
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	}

	// Validate the profile port or address
	if cfg.Profile != "" {
		if _, err := profiling.ListenAddress(cfg.Profile); err != nil {
			err := errors.Errorf("%s: %s", funcName, err)
			fmt.Fprintln(os.Stderr, err)
			fmt.Fprintln(os.Stderr, usageMessage)
			return nil, err
		}
	}

	// Don't allow ban durations that are too short.
	if cfg.BanDuration < time.Second {
		str := "%s: The banduration option may not be less than 1s -- parsed [%s]"
		err := errors.Errorf(str, funcName, cfg.BanDuration)
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	}

	// Validate any given whitelisted IP addresses and networks.
	if len(cfg.Whitelists) > 0 {
		var ip net.IP
		cfg.Whitelists = make([]*net.IPNet, 0, len(cfg.Flags.Whitelists))

		for _, addr := range cfg.Flags.Whitelists {
			_, ipnet, err := net.ParseCIDR(addr)
			if err != nil {
				ip = net.ParseIP(addr)
				if ip == nil {
					str := "%s: The whitelist value of '%s' is invalid"
					err = errors.Errorf(str, funcName, addr)
					fmt.Fprintln(os.Stderr, err)
					fmt.Fprintln(os.Stderr, usageMessage)
					return nil, err
				}
				var bits int
				if ip.To4() == nil {
					// IPv6
					bits = 128
				} else {
					bits = 32
				}
				ipnet = &net.IPNet{
					IP:   ip,
					Mask: net.CIDRMask(bits, bits),
				}
			}
			cfg.Whitelists = append(cfg.Whitelists, ipnet)
		}
	}

	// --addPeer and --connect do not mix.
	if len(cfg.AddPeers) > 0 && len(cfg.ConnectPeers) > 0 {
		str := "%s: the --addpeer and --connect options can not be " +
			"mixed"
		err := errors.Errorf(str, funcName)
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	}

	// --proxy or --connect without --listen disables listening.
	if (cfg.Proxy != "" || len(cfg.ConnectPeers) > 0) &&
		len(cfg.Listeners) == 0 {
		cfg.DisableListen = true
	}

	// ConnectPeers means no DNS seeding and no outbound peers
	if len(cfg.ConnectPeers) > 0 {
		cfg.DisableDNSSeed = true
		cfg.TargetOutboundPeers = 1
	}

	// Add the default listener if none were specified. The default
	// listener is all addresses on the listen port for the network
	// we are to connect to.
	if len(cfg.Listeners) == 0 {
		cfg.Listeners = []string{
			net.JoinHostPort("", cfg.NetParams().DefaultPort),
		}
	}

	if cfg.DisableRPC {
		log.Infof("RPC service is disabled")
	}

	// By default, RPC is only available on loopback. An explicit allowlist also
	// opens the IPv4 wildcard listener, while retaining IPv6 loopback when possible.
	if !cfg.DisableRPC && cfg.RPCAllowIPs.Set {
		hasIPv6Allowlist := false
		for _, ipNet := range cfg.RPCAllowIPNets {
			if ipNet.IP.To4() == nil && len(ipNet.IP) == net.IPv6len {
				hasIPv6Allowlist = true
				break
			}
		}
		cfg.RPCListeners = rpcListenersWithAllowlist(cfg.RPCListeners,
			cfg.NetParams().RPCPort, hasIPv6Allowlist)
	}

	// Add loopback listeners if none were specified.
	if !cfg.DisableRPC && !cfg.RPCAllowIPs.Set && len(cfg.RPCListeners) == 0 {
		rpcPort := cfg.NetParams().RPCPort
		var listeners []string

		// 1. Check and add IPv4 loopback
		ipv4Addr := net.JoinHostPort("127.0.0.1", rpcPort)
		if ln, err := net.Listen("tcp4", ipv4Addr); err == nil {
			ln.Close()
			listeners = append(listeners, ipv4Addr)
		}

		// 2. Check and add IPv6 loopback
		ipv6Addr := net.JoinHostPort("::1", rpcPort)
		if ln, err := net.Listen("tcp6", ipv6Addr); err == nil {
			ln.Close()
			listeners = append(listeners, ipv6Addr)
		}

		// 3. Fallback if neither could be bound (e.g., severe network misconfiguration)
		if len(listeners) == 0 {
			// Keep the original default behavior so the downstream listener
			// logic can fail explicitly with a clear error message.
			listeners = []string{ipv4Addr, ipv6Addr}
		}

		cfg.RPCListeners = listeners
	}

	if cfg.MaxInboundPeers < 0 {
		str := "%s: The maxinpeers option may not be less than 0 -- parsed [%d]"
		err := errors.Errorf(str, funcName, cfg.MaxInboundPeers)
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	}

	if cfg.RPCMaxConcurrentReqs < 0 {
		str := "%s: The rpcmaxwebsocketconcurrentrequests option may " +
			"not be less than 0 -- parsed [%d]"
		err := errors.Errorf(str, funcName, cfg.RPCMaxConcurrentReqs)
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	}

	if err := validateProtocolVersion(cfg.ProtocolVersion); err != nil {
		err := errors.Errorf("%s: %s", funcName, err)
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	}

	applyDeprecatedFlagAliases(cfg.Flags)

	// Validate the the minrelaytxfee.
	cfg.MinRelayTxFee, err = util.NewAmount(cfg.Flags.MinRelayTxFee)
	if err != nil {
		str := "%s: invalid minrelaytxfee: %s"
		err := errors.Errorf(str, funcName, err)
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	}

	// Disallow 0 and negative min tx fees.
	if !minRelayTxFeeIsValid(cfg.Flags.MinRelayTxFee, cfg.MinRelayTxFee) {
		str := "%s: The minrelaytxfee option must be greater than 0 -- parsed [%v]"
		err := errors.Errorf(str, funcName, cfg.Flags.MinRelayTxFee)
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	}

	// Limit the max block mass to a sane value.
	if cfg.BlockMaxMass < blockMaxMassMin || cfg.BlockMaxMass >
		blockMaxMassMax {

		str := "%s: The blockmaxmass option must be in between %d " +
			"and %d -- parsed [%d]"
		err := errors.Errorf(str, funcName, blockMaxMassMin,
			blockMaxMassMax, cfg.BlockMaxMass)
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	}

	// Look for illegal characters in the user agent comments.
	for _, uaComment := range cfg.UserAgentComments {
		if strings.ContainsAny(uaComment, "/:()") {
			err := errors.Errorf("%s: The following characters must not "+
				"appear in user agent comments: '/', ':', '(', ')'",
				funcName)
			fmt.Fprintln(os.Stderr, err)
			fmt.Fprintln(os.Stderr, usageMessage)
			return nil, err
		}
	}

	// Add default port to all listener addresses if needed and remove
	// duplicate addresses.
	cfg.Listeners, err = network.NormalizeAddresses(cfg.Listeners,
		cfg.NetParams().DefaultPort)
	if err != nil {
		return nil, err
	}

	// Add default port to all rpc listener addresses if needed and remove
	// duplicate addresses.
	cfg.RPCListeners, err = network.NormalizeAddresses(cfg.RPCListeners,
		cfg.NetParams().RPCPort)
	if err != nil {
		return nil, err
	}

	// Disallow --addpeer and --connect used together
	if len(cfg.AddPeers) > 0 && len(cfg.ConnectPeers) > 0 {
		str := "%s: --addpeer and --connect can not be used together"
		err := errors.Errorf(str, funcName)
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usageMessage)
		return nil, err
	}

	// Add default port to all added peer addresses if needed and remove
	// duplicate addresses.
	cfg.AddPeers, err = network.NormalizeAddresses(cfg.AddPeers,
		cfg.NetParams().DefaultPort)
	if err != nil {
		return nil, err
	}

	cfg.ConnectPeers, err = network.NormalizeAddresses(cfg.ConnectPeers,
		cfg.NetParams().DefaultPort)
	if err != nil {
		return nil, err
	}

	// Setup dial and DNS resolution (lookup) functions depending on the
	// specified options. The default is to use the standard
	// net.DialTimeout function as well as the system DNS resolver. When a
	// proxy is specified, the dial function is set to the proxy specific
	// dial function.
	cfg.Dial = net.DialTimeout
	cfg.Lookup = net.LookupIP
	if cfg.Proxy != "" {
		_, _, err := net.SplitHostPort(cfg.Proxy)
		if err != nil {
			str := "%s: Proxy address '%s' is invalid: %s"
			err := errors.Errorf(str, funcName, cfg.Proxy, err)
			fmt.Fprintln(os.Stderr, err)
			fmt.Fprintln(os.Stderr, usageMessage)
			return nil, err
		}

		proxy := &socks.Proxy{
			Addr:     cfg.Proxy,
			Username: cfg.ProxyUser,
			Password: cfg.ProxyPass,
		}
		cfg.Dial = proxy.DialTimeout
	}

	// Warn about missing config file only after all other configuration is
	// done. This prevents the warning on help messages and invalid
	// options. Note this should go directly before the return.
	if configFileError != nil {
		log.Warnf("%s", configFileError)
	}
	return cfg, nil
}

// createDefaultConfig copies the file sample-htnd.conf to the given destination path,
// and populates it with some randomly generated RPC username and password.
func createDefaultConfigFile(destinationPath string) error {
	// Create the destination directory if it does not exists
	err := os.MkdirAll(filepath.Dir(destinationPath), 0o700)
	if err != nil {
		return err
	}

	dest, err := os.OpenFile(destinationPath,
		os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer dest.Close()

	_, err = dest.WriteString(sampleConfig)

	return err
}

// applyDeprecatedFlagAliases copies flags given under a former name onto their current one.
func applyDeprecatedFlagAliases(cfgFlags *Flags) {
	// --coinbase-reorg-safety-margin was the name of --input-min-age-daa while it covered coinbase
	// inputs only.
	if cfgFlags.CoinbaseReorgSafetyMargin != nil {
		cfgFlags.InputMinAgeDAA = *cfgFlags.CoinbaseReorgSafetyMargin
	}
}
