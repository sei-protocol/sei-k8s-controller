package tasks

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeAutobahnKeyFiles lays down the two key files generate-identity writes
// and returns the public keys gen-autobahn-config would derive from them.
func writeAutobahnKeyFiles(t *testing.T, homeDir string) (valPub, nodePub ed25519.PublicKey) {
	t.Helper()
	configDir := filepath.Join(homeDir, "config")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	valPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	nodePub, nodePriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pvk := map[string]any{
		"address": "AA",
		"pub_key": map[string]string{"type": ed25519PubKeyTypeName, "value": base64.StdEncoding.EncodeToString(valPub)},
	}
	nk := map[string]any{
		"priv_key": map[string]string{"type": ed25519PrivKeyTypeName, "value": base64.StdEncoding.EncodeToString(nodePriv)},
	}
	for name, doc := range map[string]any{"priv_validator_key.json": pvk, "node_key.json": nk} {
		data, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(configDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return valPub, nodePub
}

func TestReadAutobahnIdentity_ProviderTextEncodings(t *testing.T) {
	homeDir := t.TempDir()
	valPub, nodePub := writeAutobahnKeyFiles(t, homeDir)

	id, err := readAutobahnIdentity(homeDir, "val-1", "bench")
	if err != nil {
		t.Fatal(err)
	}
	if want := "validator:ed25519:public:" + hex.EncodeToString(valPub); id.ValidatorPubKey != want {
		t.Errorf("validator_pubkey = %q, want %q", id.ValidatorPubKey, want)
	}
	if want := "node:ed25519:public:" + hex.EncodeToString(nodePub); id.NodePubKey != want {
		t.Errorf("node_pubkey = %q, want %q", id.NodePubKey, want)
	}
	if id.AutobahnAddress != "val-1-0.val-1.bench.svc.cluster.local:26656" {
		t.Errorf("autobahn_address = %q", id.AutobahnAddress)
	}
	if id.EVMRPCURL != "ws://val-1-0.val-1.bench.svc.cluster.local:8546" {
		t.Errorf("evmrpc_url = %q", id.EVMRPCURL)
	}
	if err := validateAutobahnIdentity("val-1", id); err != nil {
		t.Errorf("a freshly derived identity must validate: %v", err)
	}
}

func TestReadAutobahnIdentity_RejectsForeignKeyTypes(t *testing.T) {
	homeDir := t.TempDir()
	writeAutobahnKeyFiles(t, homeDir)
	pvk := filepath.Join(homeDir, "config", "priv_validator_key.json")
	if err := os.WriteFile(pvk, []byte(`{"pub_key":{"type":"tendermint/PubKeySecp256k1","value":"AA=="}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readAutobahnIdentity(homeDir, "val-1", "bench"); err == nil || !strings.Contains(err.Error(), ed25519PubKeyTypeName) {
		t.Fatalf("expected a key-type error naming %s, got %v", ed25519PubKeyTypeName, err)
	}
}

func TestValidateAutobahnIdentity(t *testing.T) {
	good := autobahnIdentity{
		ValidatorPubKey: "validator:ed25519:public:" + strings.Repeat("ab", ed25519.PublicKeySize),
		NodePubKey:      "node:ed25519:public:" + strings.Repeat("cd", ed25519.PublicKeySize),
		AutobahnAddress: "val-0.val.ns.svc.cluster.local:26656",
		EVMRPCURL:       "ws://val-0.val.ns.svc.cluster.local:8546",
	}
	tests := []struct {
		name   string
		mutate func(*autobahnIdentity)
		want   string
	}{
		{"valid", func(*autobahnIdentity) {}, ""},
		{"missing section", nil, "no autobahn section"},
		{"validator prefix", func(id *autobahnIdentity) { id.ValidatorPubKey = "node:ed25519:public:" + strings.Repeat("ab", 32) }, "validator_pubkey"},
		{"validator hex length", func(id *autobahnIdentity) { id.ValidatorPubKey = "validator:ed25519:public:abcd" }, "validator_pubkey"},
		{"node prefix", func(id *autobahnIdentity) { id.NodePubKey = "ed25519:public:" + strings.Repeat("cd", 32) }, "node_pubkey"},
		{"address without port", func(id *autobahnIdentity) { id.AutobahnAddress = "val-0.val.ns.svc.cluster.local" }, "autobahn_address"},
		{"evmrpc not a URL", func(id *autobahnIdentity) { id.EVMRPCURL = "val-0:8546" }, "evmrpc_url"},
		{"evmrpc over http", func(id *autobahnIdentity) { id.EVMRPCURL = "http://val-0.val.ns.svc.cluster.local:8545" }, "want ws or wss"},
		{"evmrpc over wss", func(id *autobahnIdentity) { id.EVMRPCURL = "wss://val-0.val.ns.svc.cluster.local:8546" }, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var id *autobahnIdentity
			if tc.mutate != nil {
				copied := good
				tc.mutate(&copied)
				id = &copied
			}
			err := validateAutobahnIdentity("val-0", id)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error mentioning %q, got %v", tc.want, err)
			}
		})
	}
}

const testEvmChainID = 713700

// The artifact must decode as the provider's AutobahnFileConfig with the
// values gen-autobahn-config writes under its default flags.
func TestBuildAutobahnConfig_MatchesGenAutobahnConfigDefaults(t *testing.T) {
	validators := []autobahnValidator{
		{ValidatorKey: "validator:ed25519:public:aa", NodeKey: "node:ed25519:public:bb", Address: "a:26656", EVMRPC: "ws://a:8546"},
		{ValidatorKey: "validator:ed25519:public:cc", NodeKey: "node:ed25519:public:dd", Address: "b:26656", EVMRPC: "ws://b:8546"},
	}
	data, err := buildAutobahnConfig(validators, &AutobahnConfigOverrides{EvmChainID: testEvmChainID})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"evm_chain_id":         "713700",
		"max_txs_per_block":    "2000",
		"max_txs_per_second":   "null",
		"allow_empty_blocks":   "false",
		"block_interval":       `"400ms"`,
		"view_timeout":         `"1.5s"`,
		"persistent_state_dir": `"data/autobahn"`,
		"dial_interval":        `"10s"`,
		"block_db":             `{"retention":"30s","gc_period":null}`,
	}
	for key, value := range want {
		raw, ok := got[key]
		if !ok {
			t.Errorf("missing %s", key)
			continue
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			t.Fatal(err)
		}
		if compact.String() != value {
			t.Errorf("%s = %s, want %s", key, compact.String(), value)
		}
	}
	for _, absent := range []string{"max_inbound_fullnode_peers", "enable_evm_proxy"} {
		if _, ok := got[absent]; ok {
			t.Errorf("%s must be omitted so the provider default applies", absent)
		}
	}
	var vals []autobahnValidator
	if err := json.Unmarshal(got["validators"], &vals); err != nil {
		t.Fatal(err)
	}
	if len(vals) != 2 || vals[0] != validators[0] || vals[1] != validators[1] {
		t.Errorf("validators round-trip mismatch: %+v", vals)
	}

	if _, err := buildAutobahnConfig(nil, &AutobahnConfigOverrides{EvmChainID: testEvmChainID}); err == nil {
		t.Error("an empty validator set must be rejected")
	}

	for _, o := range []*AutobahnConfigOverrides{nil, {}} {
		if _, err := buildAutobahnConfig(validators, o); err == nil || !strings.Contains(err.Error(), "evm_chain_id must be set") {
			t.Errorf("overrides %+v without a chain ID: error %v", o, err)
		}
	}
}

func TestBuildAutobahnConfig_Overrides(t *testing.T) {
	validators := []autobahnValidator{
		{ValidatorKey: "validator:ed25519:public:aa", NodeKey: "node:ed25519:public:bb", Address: "a:26656", EVMRPC: "ws://a:8546"},
	}
	allow := true
	maxTxs := int64(1500)
	noProxy := false
	data, err := buildAutobahnConfig(validators, &AutobahnConfigOverrides{
		EvmChainID:       testEvmChainID,
		BlockInterval:    "1s",
		AllowEmptyBlocks: &allow,
		MaxTxsPerBlock:   &maxTxs,
		EnableEvmProxy:   &noProxy,
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"max_txs_per_block":  "1500",
		"allow_empty_blocks": "true",
		"enable_evm_proxy":   "false",
		"block_interval":     `"1s"`,
		"view_timeout":       `"1.5s"`,
		"dial_interval":      `"10s"`,
	}
	for key, value := range want {
		if string(got[key]) != value {
			t.Errorf("%s = %s, want %s", key, got[key], value)
		}
	}

	disallow := false
	zero := int64(0)
	overCap := int64(2001)
	for name, o := range map[string]*AutobahnConfigOverrides{
		"above protocol cap":   {EvmChainID: testEvmChainID, MaxTxsPerBlock: &overCap},
		"unparseable duration": {EvmChainID: testEvmChainID, BlockInterval: "fast"},
		"bare number":          {EvmChainID: testEvmChainID, BlockInterval: "400"},
		"zero duration":        {EvmChainID: testEvmChainID, BlockInterval: "0s"},
		"negative duration":    {EvmChainID: testEvmChainID, BlockInterval: "-1s"},
		"zero max txs":         {EvmChainID: testEvmChainID, MaxTxsPerBlock: &zero},
	} {
		if _, err := buildAutobahnConfig(validators, o); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := buildAutobahnConfig(validators, &AutobahnConfigOverrides{EvmChainID: testEvmChainID, AllowEmptyBlocks: &disallow}); err != nil {
		t.Errorf("explicit false must be accepted: %v", err)
	}
}

func TestBuildAutobahnConfig_EvmGovernance(t *testing.T) {
	voterA := "0x00000000000000000000000000000000000000aA"
	voterB := "0x00000000000000000000000000000000000000bB"
	withVoters := func(a, b string) []autobahnValidator {
		return []autobahnValidator{
			{ValidatorKey: "validator:ed25519:public:aa", NodeKey: "node:ed25519:public:bb", Address: "a:26656", EVMRPC: "ws://a:8546", EVMVoter: a},
			{ValidatorKey: "validator:ed25519:public:cc", NodeKey: "node:ed25519:public:dd", Address: "b:26656", EVMRPC: "ws://b:8546", EVMVoter: b},
		}
	}
	gov := &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceOverrides{VotingPeriod: "5m", StartingProposalID: 7, AppliedUpgrades: []string{"v6.3.0", "v6.4.0"}}}

	data, err := buildAutobahnConfig(withVoters(voterA, voterB), gov)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Validators    []autobahnValidator `json:"validators"`
		EVMGovernance json.RawMessage     `json:"evm_governance"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, got.EVMGovernance); err != nil {
		t.Fatal(err)
	}
	// gen-autobahn-config --evm-governance-voting-period 5m
	// --evm-governance-starting-proposal-id 7: gov.DefaultParams with the
	// voting and deposit periods replaced and the expedited period halved.
	want := `{"params":{"voting_period":"5m0s","expedited_voting_period":"2m30s","min_deposit":10000000000000000000,` +
		`"max_deposit_period":"5m0s","min_expedited_deposit":20000000000000000000,"quorum":334000000000000000,` +
		`"threshold":500000000000000000,"veto_threshold":334000000000000000,"expedited_quorum":667000000000000000,` +
		`"expedited_threshold":667000000000000000},"starting_proposal_id":7,"applied_upgrades":["v6.3.0","v6.4.0"]}`
	if compact.String() != want {
		t.Errorf("evm_governance =\n%s\nwant\n%s", compact.String(), want)
	}
	if got.Validators[0].EVMVoter != voterA || got.Validators[1].EVMVoter != voterB {
		t.Errorf("evm_voter round-trip mismatch: %+v", got.Validators)
	}

	for name, tc := range map[string]struct {
		validators []autobahnValidator
		overrides  *AutobahnConfigOverrides
		wantErr    string
	}{
		"missing voter":        {withVoters(voterA, ""), gov, "evm_voter: missing"},
		"zero voter":           {withVoters(voterA, "0x0000000000000000000000000000000000000000"), gov, "zero address"},
		"non-address voter":    {withVoters(voterA, "0x12"), gov, "not an address"},
		"shared voter":         {withVoters(voterA, strings.ToLower(voterA)), gov, "shared with another validator"},
		"voter without gov":    {withVoters(voterA, voterB), &AutobahnConfigOverrides{EvmChainID: testEvmChainID}, "without evm_governance"},
		"period below floor":   {withVoters(voterA, voterB), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceOverrides{VotingPeriod: "1s"}}, "must be in"},
		"period above ceiling": {withVoters(voterA, voterB), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceOverrides{VotingPeriod: "721h"}}, "must be in"},
		"repeated upgrade":     {withVoters(voterA, voterB), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceOverrides{VotingPeriod: "5m", AppliedUpgrades: []string{"v1", "v1"}}}, "repeats"},
		"empty upgrade":        {withVoters(voterA, voterB), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceOverrides{VotingPeriod: "5m", AppliedUpgrades: []string{""}}}, "is empty"},
		"long upgrade":         {withVoters(voterA, voterB), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceOverrides{VotingPeriod: "5m", AppliedUpgrades: []string{strings.Repeat("v", 129)}}}, "longer than 128"},
		"unparseable period":   {withVoters(voterA, voterB), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceOverrides{VotingPeriod: "fast"}}, "voting period"},
	} {
		if _, err := buildAutobahnConfig(tc.validators, tc.overrides); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: error %v, want substring %q", name, err, tc.wantErr)
		}
	}
}

func TestBuildAutobahnConfig_EvmStakingAndAlloc(t *testing.T) {
	operatorA := "0x00000000000000000000000000000000000000aA"
	operatorB := "0x00000000000000000000000000000000000000bB"
	account := "0x00000000000000000000000000000000000000cc"
	validators := func(withVoters bool, a, b string) []autobahnValidator {
		vs := []autobahnValidator{
			{ValidatorKey: "validator:ed25519:public:aa", NodeKey: "node:ed25519:public:bb", Address: "a:26656", EVMRPC: "ws://a:8546", Operator: a},
			{ValidatorKey: "validator:ed25519:public:cc", NodeKey: "node:ed25519:public:dd", Address: "b:26656", EVMRPC: "ws://b:8546", Operator: b},
		}
		if withVoters {
			vs[0].EVMVoter, vs[1].EVMVoter = a, b
		}
		return vs
	}
	gov := &AutobahnEvmGovernanceOverrides{VotingPeriod: "30s"}
	staked := func(staking *AutobahnEvmStakingOverrides, alloc *AutobahnEvmAllocOverrides) *AutobahnConfigOverrides {
		return &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmGovernance: gov, EvmStaking: staking, EvmAlloc: alloc}
	}
	compact := func(t *testing.T, raw json.RawMessage) string {
		t.Helper()
		var buf bytes.Buffer
		if err := json.Compact(&buf, raw); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	type rendered struct {
		Validators []map[string]json.RawMessage `json:"validators"`
		EVMStaking json.RawMessage              `json:"evm_staking"`
		EVMAlloc   json.RawMessage              `json:"evm_alloc"`
	}
	render := func(t *testing.T, vs []autobahnValidator, o *AutobahnConfigOverrides) rendered {
		t.Helper()
		data, err := buildAutobahnConfig(vs, o)
		if err != nil {
			t.Fatal(err)
		}
		var got rendered
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}

	t.Run("default params", func(t *testing.T) {
		// gen-autobahn-config --evm-staking-self-delegation-sei 100 writes an
		// empty evm_staking, so seid applies staking.DefaultParams.
		got := render(t, validators(true, operatorA, operatorB), staked(
			&AutobahnEvmStakingOverrides{SelfDelegationSei: 100},
			&AutobahnEvmAllocOverrides{OperatorBalanceSei: 1000, Accounts: []AutobahnEvmAccountOverride{{Address: account, BalanceSei: 5}}},
		))
		if s := compact(t, got.EVMStaking); s != `{}` {
			t.Errorf("evm_staking = %s, want {}", s)
		}
		wantStakes := []string{
			`{"operator":"0x00000000000000000000000000000000000000AA","self_delegation":"0x56bc75e2d63100000","min_self_delegation":"0xde0b6b3a7640000"}`,
			`{"operator":"0x00000000000000000000000000000000000000bb","self_delegation":"0x56bc75e2d63100000","min_self_delegation":"0xde0b6b3a7640000"}`,
		}
		for i, v := range got.Validators {
			if s := compact(t, v["evm_stake"]); s != wantStakes[i] {
				t.Errorf("validator %d evm_stake = %s, want %s", i, s, wantStakes[i])
			}
			if _, ok := v["Operator"]; ok {
				t.Errorf("validator %d writes its operator as a field of its own", i)
			}
		}
		var alloc map[string]string
		if err := json.Unmarshal(got.EVMAlloc, &alloc); err != nil {
			t.Fatal(err)
		}
		wantAlloc := map[string]string{
			"0x00000000000000000000000000000000000000AA": "0x3635c9adc5dea00000",
			"0x00000000000000000000000000000000000000bb": "0x3635c9adc5dea00000",
			"0x00000000000000000000000000000000000000cc": "0x4563918244f40000",
		}
		if len(alloc) != len(wantAlloc) {
			t.Errorf("evm_alloc = %v, want %v", alloc, wantAlloc)
		}
		for addr, balance := range wantAlloc {
			if alloc[addr] != balance {
				t.Errorf("evm_alloc[%s] = %q, want %q", addr, alloc[addr], balance)
			}
		}
	})

	t.Run("param overrides", func(t *testing.T) {
		maxEntries := uint32(3)
		enabled := true
		got := render(t, validators(true, operatorA, operatorB), staked(
			&AutobahnEvmStakingOverrides{SelfDelegationSei: 100, UnbondingTime: "10m", MaxEntries: &maxEntries, CreateValidatorEnabled: &enabled},
			&AutobahnEvmAllocOverrides{OperatorBalanceSei: 100},
		))
		want := `{"params":{"unbonding_time":"10m0s","max_validators":35,"max_entries":3,"max_voting_power_ratio":"0x2c68af0bb140000","max_voting_power_enforcement_threshold":"0xf4240","create_validator_enabled":true}}`
		if s := compact(t, got.EVMStaking); s != want {
			t.Errorf("evm_staking =\n%s\nwant\n%s", s, want)
		}
	})

	t.Run("alloc without staking or governance", func(t *testing.T) {
		got := render(t, validators(false, operatorA, operatorB), &AutobahnConfigOverrides{
			EvmChainID: testEvmChainID,
			EvmAlloc:   &AutobahnEvmAllocOverrides{OperatorBalanceSei: 1},
		})
		if got.EVMStaking != nil {
			t.Errorf("evm_staking = %s, want absent", got.EVMStaking)
		}
		for i, v := range got.Validators {
			if _, ok := v["evm_voter"]; ok {
				t.Errorf("validator %d has evm_voter without evm_governance", i)
			}
			if _, ok := v["evm_stake"]; ok {
				t.Errorf("validator %d has evm_stake without evm_staking", i)
			}
		}
		if s := compact(t, got.EVMAlloc); !strings.Contains(s, `"0x00000000000000000000000000000000000000AA":"0xde0b6b3a7640000"`) {
			t.Errorf("evm_alloc = %s, want operator A funded with 1 SEI", s)
		}
	})

	t.Run("accounts only", func(t *testing.T) {
		got := render(t, validators(false, "", ""), &AutobahnConfigOverrides{
			EvmChainID: testEvmChainID,
			EvmAlloc:   &AutobahnEvmAllocOverrides{Accounts: []AutobahnEvmAccountOverride{{Address: account, BalanceSei: 5}}},
		})
		if s := compact(t, got.EVMAlloc); s != `{"0x00000000000000000000000000000000000000cc":"0x4563918244f40000"}` {
			t.Errorf("evm_alloc = %s", s)
		}
	})

	two := uint32(2)
	one := uint32(1)
	zero := uint32(0)
	funded := &AutobahnEvmAllocOverrides{OperatorBalanceSei: 1000}
	for name, tc := range map[string]struct {
		validators []autobahnValidator
		overrides  *AutobahnConfigOverrides
		wantErr    string
	}{
		"staking without governance": {validators(false, operatorA, operatorB), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmStaking: &AutobahnEvmStakingOverrides{SelfDelegationSei: 100}, EvmAlloc: funded}, "needs evm_governance"},
		"staking without alloc":      {validators(true, operatorA, operatorB), staked(&AutobahnEvmStakingOverrides{SelfDelegationSei: 100}, nil), "operator balance of at least the 100 SEI"},
		"operator balance too low":   {validators(true, operatorA, operatorB), staked(&AutobahnEvmStakingOverrides{SelfDelegationSei: 100}, &AutobahnEvmAllocOverrides{OperatorBalanceSei: 99}), "got 99 SEI"},
		"zero self-delegation":       {validators(true, operatorA, operatorB), staked(&AutobahnEvmStakingOverrides{}, funded), "at least 1 SEI"},
		"missing operator":           {validators(false, operatorA, ""), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmAlloc: funded}, "operator: missing"},
		"shared operator":            {validators(false, operatorA, strings.ToLower(operatorA)), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmAlloc: funded}, "shared with another validator"},
		"committee over max":         {validators(true, operatorA, operatorB), staked(&AutobahnEvmStakingOverrides{SelfDelegationSei: 100, MaxValidators: &one}, funded), "exceed evm_staking max_validators 1"},
		"max validators above cap":   {validators(true, operatorA, operatorB), staked(&AutobahnEvmStakingOverrides{SelfDelegationSei: 100, MaxValidators: new(uint32(101))}, funded), "max_validators must be in"},
		"zero max entries":           {validators(true, operatorA, operatorB), staked(&AutobahnEvmStakingOverrides{SelfDelegationSei: 100, MaxValidators: &two, MaxEntries: &zero}, funded), "max_entries must be positive"},
		"unbonding below floor":      {validators(true, operatorA, operatorB), staked(&AutobahnEvmStakingOverrides{SelfDelegationSei: 100, UnbondingTime: "500ms"}, funded), "unbonding time 500ms must be in"},
		"unparseable unbonding":      {validators(true, operatorA, operatorB), staked(&AutobahnEvmStakingOverrides{SelfDelegationSei: 100, UnbondingTime: "soon"}, funded), "unbonding time"},
		"alloc funds nothing":        {validators(false, operatorA, operatorB), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmAlloc: &AutobahnEvmAllocOverrides{}}, "funds no account"},
		"account is an operator":     {validators(false, operatorA, operatorB), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmAlloc: &AutobahnEvmAllocOverrides{OperatorBalanceSei: 1, Accounts: []AutobahnEvmAccountOverride{{Address: strings.ToLower(operatorB), BalanceSei: 1}}}}, "is also the operator of validator"},
		"repeated account":           {validators(false, "", ""), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmAlloc: &AutobahnEvmAllocOverrides{Accounts: []AutobahnEvmAccountOverride{{Address: account, BalanceSei: 1}, {Address: strings.ToUpper(account[2:]), BalanceSei: 1}}}}, "is also evm_alloc account 0"},
		"non-address account":        {validators(false, "", ""), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmAlloc: &AutobahnEvmAllocOverrides{Accounts: []AutobahnEvmAccountOverride{{Address: "0x12", BalanceSei: 1}}}}, "is not an address"},
		"zero account balance":       {validators(false, "", ""), &AutobahnConfigOverrides{EvmChainID: testEvmChainID, EvmAlloc: &AutobahnEvmAllocOverrides{Accounts: []AutobahnEvmAccountOverride{{Address: account}}}}, "at least 1 SEI"},
	} {
		if _, err := buildAutobahnConfig(tc.validators, tc.overrides); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("%s: error %v, want substring %q", name, err, tc.wantErr)
		}
	}
}
