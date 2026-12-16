package client

import (
	"strings"
	"testing"
)

const testEvmChainID = 713700

func TestAssembleAndUploadGenesisTask_ValidateAutobahnConfig(t *testing.T) {
	one, zero, overCap := int64(1), int64(0), int64(AutobahnMaxTxsPerBlockCeiling+1)
	cases := []struct {
		name     string
		autobahn bool
		cfg      *AutobahnConfigParams
		wantErr  string
	}{
		{name: "tendermint without config", autobahn: false},
		{name: "autobahn without config", autobahn: true, wantErr: "Autobahn requires AutobahnConfig.EvmChainID"},
		{name: "autobahn without chain id", autobahn: true, cfg: &AutobahnConfigParams{BlockInterval: "1s"}, wantErr: "Autobahn requires AutobahnConfig.EvmChainID"},
		{name: "autobahn chain id only", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID}},
		{name: "autobahn full config", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, BlockInterval: "250ms", MaxTxsPerBlock: &one}},
		{name: "config without autobahn", autobahn: false, cfg: &AutobahnConfigParams{}, wantErr: "AutobahnConfig requires Autobahn"},
		{name: "unparseable interval", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, BlockInterval: "fast"}, wantErr: `BlockInterval "fast"`},
		{name: "zero interval", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, BlockInterval: "0s"}, wantErr: "must be positive"},
		{name: "negative interval", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, BlockInterval: "-1s"}, wantErr: "must be positive"},
		{name: "zero max txs", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, MaxTxsPerBlock: &zero}, wantErr: "MaxTxsPerBlock 0"},
		{name: "over-cap max txs", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, MaxTxsPerBlock: &overCap}, wantErr: "MaxTxsPerBlock 2001"},
		{name: "governance", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceParams{VotingPeriod: "5m", StartingProposalID: 7}}},
		{name: "governance at floor", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceParams{VotingPeriod: "2s"}}},
		{name: "governance below floor", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceParams{VotingPeriod: "1s"}}, wantErr: "must be in"},
		{name: "governance above ceiling", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceParams{VotingPeriod: "721h"}}, wantErr: "must be in"},
		{name: "governance upgrades", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceParams{VotingPeriod: "5m", AppliedUpgrades: []string{"1.0.5beta upgrade", "v6.3.0", "v6.4.0"}}}},
		{name: "governance repeated upgrade", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceParams{VotingPeriod: "5m", AppliedUpgrades: []string{"v1", "v1"}}}, wantErr: `repeats "v1"`},
		{name: "governance empty upgrade", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceParams{VotingPeriod: "5m", AppliedUpgrades: []string{""}}}, wantErr: "AppliedUpgrades[0]"},
		{name: "governance unparseable", autobahn: true, cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: &AutobahnEvmGovernanceParams{VotingPeriod: "fast"}}, wantErr: `VotingPeriod "fast"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := validNonForkTask(nil)
			task.Autobahn = tc.autobahn
			task.AutobahnConfig = tc.cfg
			err := task.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("expected nil error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error: got %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestAssembleAndUploadGenesisTask_ToTaskRequest_AutobahnConfigOnlyUnderAutobahn(t *testing.T) {
	task := validNonForkTask(nil)
	task.AutobahnConfig = &AutobahnConfigParams{BlockInterval: "1s"}
	if _, present := (*task.ToTaskRequest().Params)["autobahnConfig"]; present {
		t.Fatal("autobahnConfig must not be serialized when Autobahn is false")
	}
	task.Autobahn = true
	if _, present := (*task.ToTaskRequest().Params)["autobahnConfig"]; !present {
		t.Fatal("autobahnConfig missing under Autobahn")
	}
}

func TestAssembleAndUploadGenesisTask_ValidateAutobahnStakingAndAlloc(t *testing.T) {
	gov := &AutobahnEvmGovernanceParams{VotingPeriod: "30s"}
	funded := &AutobahnEvmAllocParams{OperatorBalanceSei: 1000}
	zero := uint32(0)
	overCap := uint32(AutobahnMaxBondedValidators + 1)
	account := func(addr string, sei uint64) []AutobahnEvmAccountParam {
		return []AutobahnEvmAccountParam{{Address: addr, BalanceSei: sei}}
	}
	const addr = "0x00000000000000000000000000000000000000aA"
	cases := []struct {
		name    string
		cfg     *AutobahnConfigParams
		wantErr string
	}{
		{name: "staking", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: gov, EvmStaking: &AutobahnEvmStakingParams{SelfDelegationSei: 100, UnbondingTime: "10m"}, EvmAlloc: funded, EpochLength: 200}},
		{name: "staking without governance", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmStaking: &AutobahnEvmStakingParams{SelfDelegationSei: 100}, EvmAlloc: funded}, wantErr: "EvmStaking requires EvmGovernance"},
		{name: "staking without alloc", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: gov, EvmStaking: &AutobahnEvmStakingParams{SelfDelegationSei: 100}}, wantErr: "OperatorBalanceSei of at least SelfDelegationSei 100"},
		{name: "operator balance below self-delegation", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: gov, EvmStaking: &AutobahnEvmStakingParams{SelfDelegationSei: 100}, EvmAlloc: &AutobahnEvmAllocParams{OperatorBalanceSei: 99}}, wantErr: "at least SelfDelegationSei"},
		{name: "zero self-delegation", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: gov, EvmStaking: &AutobahnEvmStakingParams{}, EvmAlloc: funded}, wantErr: "SelfDelegationSei must be at least 1"},
		{name: "unbonding below floor", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: gov, EvmStaking: &AutobahnEvmStakingParams{SelfDelegationSei: 1, UnbondingTime: "500ms"}, EvmAlloc: funded}, wantErr: "must be in"},
		{name: "unparseable unbonding", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: gov, EvmStaking: &AutobahnEvmStakingParams{SelfDelegationSei: 1, UnbondingTime: "soon"}, EvmAlloc: funded}, wantErr: `UnbondingTime "soon"`},
		{name: "zero max validators", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: gov, EvmStaking: &AutobahnEvmStakingParams{SelfDelegationSei: 1, MaxValidators: &zero}, EvmAlloc: funded}, wantErr: "MaxValidators 0"},
		{name: "max validators above cap", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: gov, EvmStaking: &AutobahnEvmStakingParams{SelfDelegationSei: 1, MaxValidators: &overCap}, EvmAlloc: funded}, wantErr: "MaxValidators 101"},
		{name: "zero max entries", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmGovernance: gov, EvmStaking: &AutobahnEvmStakingParams{SelfDelegationSei: 1, MaxEntries: &zero}, EvmAlloc: funded}, wantErr: "MaxEntries must be positive"},
		{name: "alloc accounts only", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmAlloc: &AutobahnEvmAllocParams{Accounts: account(addr, 5)}}},
		{name: "alloc funds nothing", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmAlloc: &AutobahnEvmAllocParams{}}, wantErr: "funds no account"},
		{name: "alloc bad address", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmAlloc: &AutobahnEvmAllocParams{Accounts: account("00000000000000000000000000000000000000aA", 5)}}, wantErr: "is not a 0x-prefixed EVM address"},
		{name: "alloc zero balance", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmAlloc: &AutobahnEvmAllocParams{Accounts: account(addr, 0)}}, wantErr: "BalanceSei must be at least 1"},
		{name: "alloc repeated account", cfg: &AutobahnConfigParams{EvmChainID: testEvmChainID, EvmAlloc: &AutobahnEvmAllocParams{Accounts: append(account(addr, 1), account(strings.ToLower(addr), 1)...)}}, wantErr: "repeats"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			task := validNonForkTask(nil)
			task.Autobahn = true
			task.AutobahnConfig = tc.cfg
			err := task.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("expected nil error, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error: got %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}
