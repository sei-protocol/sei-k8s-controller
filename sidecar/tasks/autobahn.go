package tasks

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"

	"github.com/sei-protocol/sei-chain/sei-cosmos/crypto/keyring"
	sdk "github.com/sei-protocol/sei-chain/sei-cosmos/types"
)

// This file mirrors `seid tendermint gen-autobahn-config` (sei-chain
// sei-tendermint/cmd/tendermint/commands/gen_autobahn_config.go): the four
// per-validator inputs it reads, the checks it applies to each, and the JSON it
// writes with the command's default flags. The sidecar image carries no seid
// and its pinned sei-chain predates Autobahn, so the provider's shape is
// reproduced here field for field; a provider change to that command is a
// change to this file.

const (
	autobahnArtifactName = "autobahn.json"
	autobahnP2PPort      = 26656
	autobahnEVMWSPort    = 8546

	ed25519PubKeyTypeName  = "tendermint/PubKeyEd25519"
	ed25519PrivKeyTypeName = "tendermint/PrivKeyEd25519"
)

// autobahnIdentity is the Autobahn slice of a validator's identity.json: the
// public inputs gen-autobahn-config reads from a node directory, in the text
// encodings the provider writes to validator_pubkey.txt, node_pubkey.txt,
// autobahn_address.txt, evmrpc_url.txt and evm_voter.txt. EVMVoter is the
// EVM address of the validator's operator key; the assembler writes it only
// when the ceremony enables EVM governance.
type autobahnIdentity struct {
	ValidatorPubKey string `json:"validator_pubkey"`
	NodePubKey      string `json:"node_pubkey"`
	AutobahnAddress string `json:"autobahn_address"`
	EVMRPCURL       string `json:"evmrpc_url"`
	EVMVoter        string `json:"evm_voter,omitempty"`
}

// autobahnValidator matches config.AutobahnValidator's JSON. Operator is the
// EVM address of the validator's operator key, which evm_alloc funds and
// evm_stake names; it is not written as a field of its own.
type autobahnValidator struct {
	ValidatorKey string            `json:"validator_key"`
	NodeKey      string            `json:"node_key"`
	Address      string            `json:"address"`
	EVMRPC       string            `json:"evmrpc"`
	EVMVoter     string            `json:"evm_voter,omitempty"`
	EVMStake     *autobahnEVMStake `json:"evm_stake,omitempty"`
	Operator     string            `json:"-"`
}

// autobahnEVMStake matches config.EVMGenesisStake's JSON: amounts are wei,
// written as hex strings.
type autobahnEVMStake struct {
	Operator          string `json:"operator"`
	SelfDelegation    string `json:"self_delegation"`
	MinSelfDelegation string `json:"min_self_delegation"`
}

// autobahnBlockDBConfig matches config.AutobahnBlockDBConfig's JSON.
type autobahnBlockDBConfig struct {
	Retention *string `json:"retention"`
	GCPeriod  *string `json:"gc_period"`
}

// autobahnFileConfig matches config.AutobahnFileConfig's JSON for the fields
// gen-autobahn-config populates. Optional fields the command leaves absent and
// that the provider marks omitzero are omitted here too.
type autobahnFileConfig struct {
	EVMChainID         uint64                 `json:"evm_chain_id"`
	Validators         []autobahnValidator    `json:"validators"`
	MaxTxsPerBlock     uint64                 `json:"max_txs_per_block"`
	MaxTxsPerSecond    *uint64                `json:"max_txs_per_second"`
	AllowEmptyBlocks   bool                   `json:"allow_empty_blocks"`
	EnableEvmProxy     *bool                  `json:"enable_evm_proxy,omitempty"`
	BlockInterval      string                 `json:"block_interval"`
	ViewTimeout        string                 `json:"view_timeout"`
	PersistentStateDir string                 `json:"persistent_state_dir"`
	DialInterval       string                 `json:"dial_interval"`
	BlockDB            autobahnBlockDBConfig  `json:"block_db"`
	EVMGovernance      *autobahnEVMGovernance `json:"evm_governance,omitempty"`
	EVMStaking         *autobahnEVMStaking    `json:"evm_staking,omitempty"`
	EVMAlloc           map[string]string      `json:"evm_alloc,omitempty"`
}

// autobahnEVMStaking matches config.EVMStaking's JSON. Nil Params leaves the
// staking precompile's defaults in force.
type autobahnEVMStaking struct {
	Params *autobahnEVMStakingParams `json:"params,omitempty"`
}

// autobahnEVMStakingParams matches config.EVMStakingParams's JSON:
// unbonding_time is a duration string, and the ratio (1e18-scaled) and
// threshold are hex strings.
type autobahnEVMStakingParams struct {
	UnbondingTime                      string `json:"unbonding_time"`
	MaxValidators                      uint32 `json:"max_validators"`
	MaxEntries                         uint32 `json:"max_entries"`
	MaxVotingPowerRatio                string `json:"max_voting_power_ratio"`
	MaxVotingPowerEnforcementThreshold string `json:"max_voting_power_enforcement_threshold"`
	CreateValidatorEnabled             bool   `json:"create_validator_enabled,omitempty"`
}

// autobahnEVMGovernance matches config.EVMGovernance's JSON.
type autobahnEVMGovernance struct {
	Params             autobahnEVMGovernanceParams `json:"params"`
	StartingProposalID uint64                      `json:"starting_proposal_id,omitempty"`
	AppliedUpgrades    []string                    `json:"applied_upgrades,omitempty"`
}

// autobahnEVMGovernanceParams matches config.EVMGovernanceParams's JSON:
// periods are duration strings, deposits wei, ratios 1e18-scaled.
type autobahnEVMGovernanceParams struct {
	VotingPeriod          string   `json:"voting_period"`
	ExpeditedVotingPeriod string   `json:"expedited_voting_period"`
	MinDeposit            *big.Int `json:"min_deposit"`
	MaxDepositPeriod      string   `json:"max_deposit_period"`
	MinExpeditedDeposit   *big.Int `json:"min_expedited_deposit"`
	Quorum                uint64   `json:"quorum"`
	Threshold             uint64   `json:"threshold"`
	VetoThreshold         uint64   `json:"veto_threshold"`
	ExpeditedQuorum       uint64   `json:"expedited_quorum"`
	ExpeditedThreshold    uint64   `json:"expedited_threshold"`
}

// autobahnAddressFor returns the P2P host:port the ceremony advertises for a
// validator, the same in-cluster DNS name peers.json uses.
func autobahnAddressFor(nodeName, namespace string) string {
	return fmt.Sprintf("%s-0.%s.%s.svc.cluster.local:%d", nodeName, nodeName, namespace, autobahnP2PPort)
}

// autobahnEVMRPCURLFor returns the EVM-RPC URL the ceremony advertises for a
// validator's mempool shard: its EVM WebSocket listener, which validators dial
// to proxy transactions to the shard's owner.
func autobahnEVMRPCURLFor(nodeName, namespace string) string {
	return fmt.Sprintf("ws://%s-0.%s.%s.svc.cluster.local:%d", nodeName, nodeName, namespace, autobahnEVMWSPort)
}

// readAutobahnIdentity derives the validator's Autobahn public inputs from the
// key files generate-identity wrote under <home>/config.
func readAutobahnIdentity(homeDir, nodeName, namespace string) (*autobahnIdentity, error) {
	configDir := filepath.Join(homeDir, "config")
	valPub, err := readValidatorPubKey(filepath.Join(configDir, "priv_validator_key.json"))
	if err != nil {
		return nil, err
	}
	nodePub, err := readNodePubKey(filepath.Join(configDir, "node_key.json"))
	if err != nil {
		return nil, err
	}
	return &autobahnIdentity{
		ValidatorPubKey: "validator:" + ed25519PubKeyString(valPub),
		NodePubKey:      "node:" + ed25519PubKeyString(nodePub),
		AutobahnAddress: autobahnAddressFor(nodeName, namespace),
		EVMRPCURL:       autobahnEVMRPCURLFor(nodeName, namespace),
	}, nil
}

// ed25519PubKeyString is crypto/ed25519.PublicKey.String in the provider.
func ed25519PubKeyString(pub ed25519.PublicKey) string {
	return "ed25519:public:" + hex.EncodeToString(pub)
}

// readEVMVoter returns the EVM address of the operator key generate-gentx
// added to the test keyring: the address gentx associates with the
// validator's account, and the one evm_governance names as its voter.
func readEVMVoter(homeDir string) (string, error) {
	kb, err := keyring.New(sdk.KeyringServiceName(), keyring.BackendTest, homeDir, nil)
	if err != nil {
		return "", fmt.Errorf("opening keyring: %w", err)
	}
	info, err := kb.Key(validatorKeyName)
	if err != nil {
		return "", fmt.Errorf("reading key %q: %w", validatorKeyName, err)
	}
	pub, err := ethcrypto.DecompressPubkey(info.GetPubKey().Bytes())
	if err != nil {
		return "", fmt.Errorf("key %q is not a secp256k1 key: %w", validatorKeyName, err)
	}
	return ethcrypto.PubkeyToAddress(*pub).Hex(), nil
}

// checkEVMVoter is the provider's evm_voter check: a hex address, not zero.
func checkEVMVoter(s string) error {
	if s == "" {
		return fmt.Errorf("missing")
	}
	if !common.IsHexAddress(s) {
		return fmt.Errorf("%q is not an address", s)
	}
	if common.HexToAddress(s) == (common.Address{}) {
		return fmt.Errorf("is the zero address")
	}
	return nil
}

type typedKeyJSON struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

func readValidatorPubKey(path string) (ed25519.PublicKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", filepath.Base(path), err)
	}
	var key struct {
		PubKey typedKeyJSON `json:"pub_key"`
	}
	if err := json.Unmarshal(data, &key); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", filepath.Base(path), err)
	}
	if key.PubKey.Type != ed25519PubKeyTypeName {
		return nil, fmt.Errorf("%s: pub_key type %q, want %s", filepath.Base(path), key.PubKey.Type, ed25519PubKeyTypeName)
	}
	raw, err := base64.StdEncoding.DecodeString(key.PubKey.Value)
	if err != nil {
		return nil, fmt.Errorf("%s: decoding pub_key: %w", filepath.Base(path), err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("%s: pub_key is %d bytes, want %d", filepath.Base(path), len(raw), ed25519.PublicKeySize)
	}
	return ed25519.PublicKey(raw), nil
}

func readNodePubKey(path string) (ed25519.PublicKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", filepath.Base(path), err)
	}
	var key struct {
		PrivKey typedKeyJSON `json:"priv_key"`
	}
	if err := json.Unmarshal(data, &key); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", filepath.Base(path), err)
	}
	if key.PrivKey.Type != ed25519PrivKeyTypeName {
		return nil, fmt.Errorf("%s: priv_key type %q, want %s", filepath.Base(path), key.PrivKey.Type, ed25519PrivKeyTypeName)
	}
	raw, err := base64.StdEncoding.DecodeString(key.PrivKey.Value)
	if err != nil {
		return nil, fmt.Errorf("%s: decoding priv_key: %w", filepath.Base(path), err)
	}
	if len(raw) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("%s: priv_key is %d bytes, want %d", filepath.Base(path), len(raw), ed25519.PrivateKeySize)
	}
	return ed25519.PrivateKey(raw).Public().(ed25519.PublicKey), nil
}

// validateAutobahnIdentity applies the checks gen-autobahn-config applies when
// it parses each node directory, naming the validator and the field on failure.
func validateAutobahnIdentity(nodeName string, id *autobahnIdentity) error {
	if id == nil {
		return fmt.Errorf("validator %s: identity.json has no autobahn section; its upload-genesis-artifacts ran without engine Autobahn", nodeName)
	}
	if err := checkPrefixedPubKey(id.ValidatorPubKey, "validator:"); err != nil {
		return fmt.Errorf("validator %s: validator_pubkey: %w", nodeName, err)
	}
	if err := checkPrefixedPubKey(id.NodePubKey, "node:"); err != nil {
		return fmt.Errorf("validator %s: node_pubkey: %w", nodeName, err)
	}
	if err := checkHostPort(id.AutobahnAddress); err != nil {
		return fmt.Errorf("validator %s: autobahn_address: %w", nodeName, err)
	}
	if err := checkRPCURL(id.EVMRPCURL); err != nil {
		return fmt.Errorf("validator %s: evmrpc_url: %w", nodeName, err)
	}
	return nil
}

func checkPrefixedPubKey(s, prefix string) error {
	if s == "" {
		return fmt.Errorf("missing")
	}
	rest := strings.TrimPrefix(s, prefix)
	if rest == s {
		return fmt.Errorf("%q lacks the %q prefix", s, prefix)
	}
	hexPart := strings.TrimPrefix(rest, "ed25519:public:")
	if hexPart == rest {
		return fmt.Errorf("%q lacks the ed25519:public: prefix", s)
	}
	raw, err := hex.DecodeString(hexPart)
	if err != nil {
		return fmt.Errorf("%q: %w", s, err)
	}
	if len(raw) != ed25519.PublicKeySize {
		return fmt.Errorf("%q is %d bytes, want %d", s, len(raw), ed25519.PublicKeySize)
	}
	return nil
}

func checkHostPort(s string) error {
	if s == "" {
		return fmt.Errorf("missing")
	}
	_, port, err := net.SplitHostPort(s)
	if err != nil {
		return err
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return fmt.Errorf("port %q: %w", port, err)
	}
	return nil
}

// checkRPCURL is the provider's utils.CheckRPCURL: a ws or wss URL with a host
// and no userinfo.
func checkRPCURL(s string) error {
	if s == "" {
		return fmt.Errorf("missing")
	}
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "ws" && u.Scheme != "wss" {
		return fmt.Errorf("scheme %q, want ws or wss", u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("missing host")
	}
	if u.User != nil {
		return fmt.Errorf("userinfo not allowed")
	}
	return nil
}

// autobahnProtocolMaxTxsPerBlock mirrors sei-tendermint autobahn/types.MaxTxsPerBlock,
// the ceiling the producer clamps max_txs_per_block to.
const autobahnProtocolMaxTxsPerBlock = 2_000

// AutobahnConfigOverrides sets values in the rendered autobahn.json, except
// EpochLength, which is genesis.json's autobahn.epoch_length. EvmChainID is
// evm_chain_id and is required; any other field left unset keeps the
// gen-autobahn-config or seid default.
type AutobahnConfigOverrides struct {
	EvmChainID       uint64                          `json:"evmChainId"`
	BlockInterval    string                          `json:"blockInterval,omitempty"`
	AllowEmptyBlocks *bool                           `json:"allowEmptyBlocks,omitempty"`
	MaxTxsPerBlock   *int64                          `json:"maxTxsPerBlock,omitempty"`
	EnableEvmProxy   *bool                           `json:"enableEvmProxy,omitempty"`
	EvmGovernance    *AutobahnEvmGovernanceOverrides `json:"evmGovernance,omitempty"`
	EvmStaking       *AutobahnEvmStakingOverrides    `json:"evmStaking,omitempty"`
	EvmAlloc         *AutobahnEvmAllocOverrides      `json:"evmAlloc,omitempty"`
	EpochLength      uint64                          `json:"epochLength,omitempty"`
}

// AutobahnEvmStakingOverrides enables evm_staking as gen-autobahn-config's
// --evm-staking-self-delegation-sei does: every validator's operator
// self-delegates SelfDelegationSei whole SEI, with a 1 SEI minimum. The other
// fields replace one staking default each; when any is set the assembler
// writes the full params object.
type AutobahnEvmStakingOverrides struct {
	SelfDelegationSei      uint64  `json:"selfDelegationSei"`
	UnbondingTime          string  `json:"unbondingTime,omitempty"`
	MaxValidators          *uint32 `json:"maxValidators,omitempty"`
	MaxEntries             *uint32 `json:"maxEntries,omitempty"`
	CreateValidatorEnabled *bool   `json:"createValidatorEnabled,omitempty"`
}

// AutobahnEvmAllocOverrides is evm_alloc: OperatorBalanceSei whole SEI for
// every validator's operator, plus each of Accounts.
type AutobahnEvmAllocOverrides struct {
	OperatorBalanceSei uint64                       `json:"operatorBalanceSei,omitempty"`
	Accounts           []AutobahnEvmAccountOverride `json:"accounts,omitempty"`
}

// AutobahnEvmAccountOverride is one evm_alloc account and its balance in
// whole SEI.
type AutobahnEvmAccountOverride struct {
	Address    string `json:"address"`
	BalanceSei uint64 `json:"balanceSei"`
}

// AutobahnEvmGovernanceOverrides enables evm_governance as
// gen-autobahn-config's --evm-governance-voting-period and
// --evm-governance-starting-proposal-id do. The command also writes the
// running binary's release list as applied_upgrades; the sidecar cannot read
// that list, so the operator supplies it as AppliedUpgrades, and empty starts
// the chain past no upgrade.
type AutobahnEvmGovernanceOverrides struct {
	VotingPeriod       string   `json:"votingPeriod"`
	StartingProposalID uint64   `json:"startingProposalId,omitempty"`
	AppliedUpgrades    []string `json:"appliedUpgrades,omitempty"`
}

// Bounds gen-autobahn-config and gov's params validation put on the voting
// period: the command's 2s floor, and params.MaxVotingPeriod.
const (
	autobahnMinGovVotingPeriod = 2 * time.Second
	autobahnMaxGovVotingPeriod = 30 * 24 * time.Hour
	// autobahnMaxUpgradeName is the upgrade precompile's MaxNameLength.
	autobahnMaxUpgradeName = 128
)

// weiPerUsei mirrors the gov precompile's deposit unit.
var weiPerUsei = big.NewInt(1_000_000_000_000)

// buildAutobahnEVMGovernance mirrors buildGenEVMGovernance: x/gov's default
// params (gov.DefaultParams) with VotingPeriod as the voting and deposit
// period and half of it as the expedited voting period.
func buildAutobahnEVMGovernance(o *AutobahnEvmGovernanceOverrides) (*autobahnEVMGovernance, error) {
	d, err := time.ParseDuration(o.VotingPeriod)
	if err != nil {
		return nil, fmt.Errorf("autobahn: evm_governance voting period %q: %w", o.VotingPeriod, err)
	}
	if d < autobahnMinGovVotingPeriod || d > autobahnMaxGovVotingPeriod {
		return nil, fmt.Errorf("autobahn: evm_governance voting period %s must be in [%s, %s]", d, autobahnMinGovVotingPeriod, autobahnMaxGovVotingPeriod)
	}
	// upgrade.CheckGenesisNames: non-empty, at most MaxNameLength, no repeats.
	seen := make(map[string]bool, len(o.AppliedUpgrades))
	for i, name := range o.AppliedUpgrades {
		switch {
		case name == "":
			return nil, fmt.Errorf("autobahn: evm_governance applied upgrade %d is empty", i)
		case len(name) > autobahnMaxUpgradeName:
			return nil, fmt.Errorf("autobahn: evm_governance applied upgrade %d is longer than %d bytes", i, autobahnMaxUpgradeName)
		case seen[name]:
			return nil, fmt.Errorf("autobahn: evm_governance applied upgrade %q repeats", name)
		}
		seen[name] = true
	}
	return &autobahnEVMGovernance{
		Params: autobahnEVMGovernanceParams{
			VotingPeriod:          d.String(),
			ExpeditedVotingPeriod: (d / 2).String(),
			MinDeposit:            new(big.Int).Mul(big.NewInt(10_000_000), weiPerUsei),
			MaxDepositPeriod:      d.String(),
			MinExpeditedDeposit:   new(big.Int).Mul(big.NewInt(20_000_000), weiPerUsei),
			Quorum:                334_000_000_000_000_000,
			Threshold:             500_000_000_000_000_000,
			VetoThreshold:         334_000_000_000_000_000,
			ExpeditedQuorum:       667_000_000_000_000_000,
			ExpeditedThreshold:    667_000_000_000_000_000,
		},
		StartingProposalID: o.StartingProposalID,
		AppliedUpgrades:    o.AppliedUpgrades,
	}, nil
}

// checkAutobahnVoters is the provider's validateEVMGovernance voter rule: with
// governance, every validator has a distinct valid evm_voter; without it, none
// has one.
func checkAutobahnVoters(validators []autobahnValidator, governance bool) error {
	seen := make(map[common.Address]bool, len(validators))
	for _, v := range validators {
		if !governance {
			if v.EVMVoter != "" {
				return fmt.Errorf("autobahn: validator %s sets evm_voter without evm_governance", v.ValidatorKey)
			}
			continue
		}
		if err := checkEVMVoter(v.EVMVoter); err != nil {
			return fmt.Errorf("autobahn: validator %s evm_voter: %w", v.ValidatorKey, err)
		}
		addr := common.HexToAddress(v.EVMVoter)
		if seen[addr] {
			return fmt.Errorf("autobahn: validator %s evm_voter %s is shared with another validator", v.ValidatorKey, addr.Hex())
		}
		seen[addr] = true
	}
	return nil
}

// Staking defaults (staking.DefaultParams) and the bounds params.Staking.Validate
// puts on them, written in full when an override names any staking param.
const (
	autobahnDefaultUnbondingTime        = 21 * 24 * time.Hour
	autobahnDefaultMaxValidators uint32 = 35
	autobahnDefaultMaxEntries    uint32 = 7
	autobahnMinUnbondingTime            = time.Second
	autobahnMaxUnbondingTime            = time.Duration(1 << 62)
	autobahnMaxBondedValidators  uint32 = 100
)

var (
	// weiPerSei is the wei in one SEI.
	weiPerSei                                         = big.NewInt(1_000_000_000_000_000_000)
	autobahnDefaultMaxVotingPowerRatio                = big.NewInt(200_000_000_000_000_000)
	autobahnDefaultMaxVotingPowerEnforcementThreshold = big.NewInt(1_000_000)
)

// seiToWeiHex returns sei whole SEI as wei in the hex encoding evm_stake and
// evm_alloc amounts use.
func seiToWeiHex(sei uint64) string {
	return hexutil.EncodeBig(new(big.Int).Mul(new(big.Int).SetUint64(sei), weiPerSei))
}

// buildAutobahnEVMStaking returns evm_staking for a committee of the given
// size: no params, as gen-autobahn-config writes, unless o names one, and then
// the staking defaults for the rest. max_validators must cover the committee,
// since staking refuses a genesis that leaves a validator unbonded.
func buildAutobahnEVMStaking(o *AutobahnEvmStakingOverrides, committee int) (*autobahnEVMStaking, error) {
	if o.SelfDelegationSei == 0 {
		return nil, fmt.Errorf("autobahn: evm_staking self-delegation must be at least 1 SEI")
	}
	params := autobahnEVMStakingParams{
		UnbondingTime:                      autobahnDefaultUnbondingTime.String(),
		MaxValidators:                      autobahnDefaultMaxValidators,
		MaxEntries:                         autobahnDefaultMaxEntries,
		MaxVotingPowerRatio:                hexutil.EncodeBig(autobahnDefaultMaxVotingPowerRatio),
		MaxVotingPowerEnforcementThreshold: hexutil.EncodeBig(autobahnDefaultMaxVotingPowerEnforcementThreshold),
	}
	if o.UnbondingTime != "" {
		d, err := time.ParseDuration(o.UnbondingTime)
		if err != nil {
			return nil, fmt.Errorf("autobahn: evm_staking unbonding time %q: %w", o.UnbondingTime, err)
		}
		if d < autobahnMinUnbondingTime || d > autobahnMaxUnbondingTime {
			return nil, fmt.Errorf("autobahn: evm_staking unbonding time %s must be in [%s, %s]", d, autobahnMinUnbondingTime, autobahnMaxUnbondingTime)
		}
		params.UnbondingTime = d.String()
	}
	if o.MaxValidators != nil {
		if *o.MaxValidators == 0 || *o.MaxValidators > autobahnMaxBondedValidators {
			return nil, fmt.Errorf("autobahn: evm_staking max_validators must be in [1, %d], got %d", autobahnMaxBondedValidators, *o.MaxValidators)
		}
		params.MaxValidators = *o.MaxValidators
	}
	if o.MaxEntries != nil {
		if *o.MaxEntries == 0 {
			return nil, fmt.Errorf("autobahn: evm_staking max_entries must be positive")
		}
		params.MaxEntries = *o.MaxEntries
	}
	if o.CreateValidatorEnabled != nil {
		params.CreateValidatorEnabled = *o.CreateValidatorEnabled
	}
	if committee > int(params.MaxValidators) {
		return nil, fmt.Errorf("autobahn: %d validators exceed evm_staking max_validators %d; staking must bond every validator at the first block", committee, params.MaxValidators)
	}
	if o.UnbondingTime == "" && o.MaxValidators == nil && o.MaxEntries == nil && o.CreateValidatorEnabled == nil {
		return &autobahnEVMStaking{}, nil
	}
	return &autobahnEVMStaking{Params: &params}, nil
}

// checkAutobahnOperators requires every validator to have a distinct valid
// operator address.
func checkAutobahnOperators(validators []autobahnValidator) error {
	seen := make(map[common.Address]bool, len(validators))
	for _, v := range validators {
		if err := checkEVMVoter(v.Operator); err != nil {
			return fmt.Errorf("autobahn: validator %s operator: %w", v.ValidatorKey, err)
		}
		addr := common.HexToAddress(v.Operator)
		if seen[addr] {
			return fmt.Errorf("autobahn: validator %s operator %s is shared with another validator", v.ValidatorKey, addr.Hex())
		}
		seen[addr] = true
	}
	return nil
}

// withAutobahnEVMStakes returns a copy of validators in which each operator
// self-delegates selfDelegationSei whole SEI, with gen-autobahn-config's 1 SEI
// minimum self-delegation.
func withAutobahnEVMStakes(validators []autobahnValidator, selfDelegationSei uint64) []autobahnValidator {
	staked := slices.Clone(validators)
	for i := range staked {
		staked[i].EVMStake = &autobahnEVMStake{
			Operator:          common.HexToAddress(staked[i].Operator).Hex(),
			SelfDelegation:    seiToWeiHex(selfDelegationSei),
			MinSelfDelegation: seiToWeiHex(1),
		}
	}
	return staked
}

// buildAutobahnEVMAlloc returns evm_alloc: o.OperatorBalanceSei for each
// validator's operator and each of o.Accounts. An account may neither repeat
// nor be an operator, and the alloc must fund at least one account, as seid
// requires.
func buildAutobahnEVMAlloc(validators []autobahnValidator, o *AutobahnEvmAllocOverrides) (map[string]string, error) {
	alloc := make(map[string]string, len(validators)+len(o.Accounts))
	holder := make(map[common.Address]string, len(validators)+len(o.Accounts))
	if o.OperatorBalanceSei > 0 {
		for _, v := range validators {
			addr := common.HexToAddress(v.Operator)
			alloc[addr.Hex()] = seiToWeiHex(o.OperatorBalanceSei)
			holder[addr] = "the operator of validator " + v.ValidatorKey
		}
	}
	for i, account := range o.Accounts {
		if !common.IsHexAddress(account.Address) {
			return nil, fmt.Errorf("autobahn: evm_alloc account %d: %q is not an address", i, account.Address)
		}
		if account.BalanceSei == 0 {
			return nil, fmt.Errorf("autobahn: evm_alloc account %s: balance must be at least 1 SEI", account.Address)
		}
		addr := common.HexToAddress(account.Address)
		if prev, ok := holder[addr]; ok {
			return nil, fmt.Errorf("autobahn: evm_alloc account %s is also %s", addr.Hex(), prev)
		}
		alloc[addr.Hex()] = seiToWeiHex(account.BalanceSei)
		holder[addr] = fmt.Sprintf("evm_alloc account %d", i)
	}
	if len(alloc) == 0 {
		return nil, fmt.Errorf("autobahn: evm_alloc funds no account")
	}
	return alloc, nil
}

// applyAutobahnEVMStakingAndAlloc writes overrides' evm_staking, the evm_stake
// of each of cfg's validators, and evm_alloc into cfg. Staking needs
// evm_governance and an operator balance that pays each self-delegation, the
// checks seid applies before it starts the chain.
func applyAutobahnEVMStakingAndAlloc(cfg *autobahnFileConfig, overrides *AutobahnConfigOverrides) error {
	staking, alloc := overrides.EvmStaking, overrides.EvmAlloc
	var operatorBalanceSei uint64
	if alloc != nil {
		operatorBalanceSei = alloc.OperatorBalanceSei
	}
	if staking != nil || operatorBalanceSei > 0 {
		if err := checkAutobahnOperators(cfg.Validators); err != nil {
			return err
		}
	}
	if staking != nil {
		if cfg.EVMGovernance == nil {
			return fmt.Errorf("autobahn: evm_staking needs evm_governance")
		}
		evmStaking, err := buildAutobahnEVMStaking(staking, len(cfg.Validators))
		if err != nil {
			return err
		}
		if operatorBalanceSei < staking.SelfDelegationSei {
			return fmt.Errorf("autobahn: evm_staking needs an evm_alloc operator balance of at least the %d SEI self-delegation, got %d SEI", staking.SelfDelegationSei, operatorBalanceSei)
		}
		cfg.EVMStaking = evmStaking
		cfg.Validators = withAutobahnEVMStakes(cfg.Validators, staking.SelfDelegationSei)
	}
	if alloc != nil {
		evmAlloc, err := buildAutobahnEVMAlloc(cfg.Validators, alloc)
		if err != nil {
			return err
		}
		cfg.EVMAlloc = evmAlloc
	}
	return nil
}

// buildAutobahnConfig renders autobahn.json for the given validators, in the
// order given, which is the ceremony's ordinal order. With only the chain ID
// in overrides, it writes what `seid tendermint gen-autobahn-config <dirs>
// --evm-chain-id <id>` writes with its other flags at their defaults: 2000
// txs/block, empty blocks off, 400ms blocks, 1500ms view timeout, 10s dial
// interval, state under data/autobahn with a 30s BlockDB retention, and no
// enable_evm_proxy, evm_governance, evm_staking or evm_alloc. Every other
// override replaces one of those defaults and is checked against the bounds
// seid applies. EvmGovernance needs an evm_voter on every validator and
// forbids one without it; EvmStaking and an operator balance need an operator
// on every validator.
func buildAutobahnConfig(validators []autobahnValidator, overrides *AutobahnConfigOverrides) ([]byte, error) {
	if len(validators) == 0 {
		return nil, fmt.Errorf("autobahn: no validators")
	}
	if overrides == nil || overrides.EvmChainID == 0 {
		return nil, fmt.Errorf("autobahn: evm_chain_id must be set")
	}
	retention := (30 * time.Second).String()
	cfg := autobahnFileConfig{
		EVMChainID:         overrides.EvmChainID,
		Validators:         validators,
		MaxTxsPerBlock:     autobahnProtocolMaxTxsPerBlock,
		AllowEmptyBlocks:   false,
		BlockInterval:      (400 * time.Millisecond).String(),
		ViewTimeout:        (1500 * time.Millisecond).String(),
		PersistentStateDir: "data/autobahn",
		DialInterval:       (10 * time.Second).String(),
		BlockDB:            autobahnBlockDBConfig{Retention: &retention},
	}
	if overrides.BlockInterval != "" {
		d, err := time.ParseDuration(overrides.BlockInterval)
		if err != nil {
			return nil, fmt.Errorf("autobahn: block_interval %q: %w", overrides.BlockInterval, err)
		}
		if d <= 0 {
			return nil, fmt.Errorf("autobahn: block_interval must be > 0, got %q", overrides.BlockInterval)
		}
		cfg.BlockInterval = d.String()
	}
	if overrides.AllowEmptyBlocks != nil {
		cfg.AllowEmptyBlocks = *overrides.AllowEmptyBlocks
	}
	if overrides.MaxTxsPerBlock != nil {
		if *overrides.MaxTxsPerBlock < 1 || *overrides.MaxTxsPerBlock > autobahnProtocolMaxTxsPerBlock {
			return nil, fmt.Errorf("autobahn: max_txs_per_block must be in [1, %d], got %d", autobahnProtocolMaxTxsPerBlock, *overrides.MaxTxsPerBlock)
		}
		cfg.MaxTxsPerBlock = uint64(*overrides.MaxTxsPerBlock)
	}
	if overrides.EnableEvmProxy != nil {
		cfg.EnableEvmProxy = overrides.EnableEvmProxy
	}
	if overrides.EvmGovernance != nil {
		governance, err := buildAutobahnEVMGovernance(overrides.EvmGovernance)
		if err != nil {
			return nil, err
		}
		cfg.EVMGovernance = governance
	}
	if err := checkAutobahnVoters(validators, cfg.EVMGovernance != nil); err != nil {
		return nil, err
	}
	if err := applyAutobahnEVMStakingAndAlloc(&cfg, overrides); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("autobahn: marshaling config: %w", err)
	}
	return data, nil
}
