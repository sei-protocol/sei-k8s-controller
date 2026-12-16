//go:build envtest

package envtest_test

import (
	"fmt"
	"strings"
	"testing"

	. "github.com/onsi/gomega"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	seiv1alpha1 "github.com/sei-protocol/sei-k8s-controller/api/v1alpha1"
	"github.com/sei-protocol/sei-k8s-controller/internal/controller/seinetwork/envtest/fixtures"
)

// testEvmChainID is a local Giga test chain ID, distinct from arctic-1's 713715.
const testEvmChainID = 713700

// The network's spec.consensus is stamped onto every validator child at
// creation; the engine is create-only on both Kinds so nothing later diverges.
func TestConsensus_PropagatesToValidators(t *testing.T) {
	g := NewWithT(t)
	ns := makeNamespace(t)

	network := fixtures.NewNetwork(ns, "consensus-autobahn", fixtures.WithReplicas(2))
	allow := true
	network.Spec.Consensus = &seiv1alpha1.NetworkConsensusSpec{
		ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn, EvmOnly: true},
		Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), BlockInterval: "1s", AllowEmptyBlocks: &allow},
	}
	network.Spec.Genesis.ConsensusParams = &apiextensionsv1.JSON{Raw: []byte(`{"block":{"max_gas":"35000000"}}`)}
	g.Expect(testCli.Create(testCtx, network)).To(Succeed())

	for _, name := range []string{network.Name + "-0", network.Name + "-1"} {
		key := types.NamespacedName{Name: name, Namespace: ns}
		waitFor(t, func() bool {
			child := &seiv1alpha1.SeiNode{}
			if err := testCli.Get(testCtx, key, child); err != nil {
				return false
			}
			return child.Spec.Consensus != nil &&
				child.Spec.Consensus.Engine == seiv1alpha1.ConsensusEngineAutobahn &&
				child.Spec.Consensus.EvmOnly
		}, name+" carries the network's consensus")
	}

	stored := &seiv1alpha1.SeiNetwork{}
	g.Expect(testCli.Get(testCtx, client.ObjectKeyFromObject(network), stored)).To(Succeed())
	g.Expect(stored.Spec.Genesis.ConsensusParams).NotTo(BeNil())
	g.Expect(string(stored.Spec.Genesis.ConsensusParams.Raw)).To(MatchJSON(`{"block":{"max_gas":"35000000"}}`))
	g.Expect(stored.Spec.Consensus.Autobahn).NotTo(BeNil())
	g.Expect(stored.Spec.Consensus.Autobahn.BlockInterval).To(Equal("1s"))
}

// The typed spec.executionEngine is stamped onto every validator child verbatim
// so the child's effective engine is read from the same field the network set.
func TestExecutionEngine_PropagatesToValidators(t *testing.T) {
	g := NewWithT(t)
	ns := makeNamespace(t)
	off := false

	network := fixtures.NewNetwork(ns, "engine-evm-only", fixtures.WithReplicas(2))
	network.Spec.Consensus = &seiv1alpha1.NetworkConsensusSpec{
		ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
		Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID))},
	}
	network.Spec.ExecutionEngine = &seiv1alpha1.ExecutionEngineSpec{
		Mode:    seiv1alpha1.ExecutionEngineEvmOnly,
		EvmOnly: &seiv1alpha1.EvmOnlyExecutionSpec{HttpEnabled: &off},
	}
	g.Expect(testCli.Create(testCtx, network)).To(Succeed())

	for _, name := range []string{network.Name + "-0", network.Name + "-1"} {
		key := types.NamespacedName{Name: name, Namespace: ns}
		waitFor(t, func() bool {
			child := &seiv1alpha1.SeiNode{}
			if err := testCli.Get(testCtx, key, child); err != nil {
				return false
			}
			return child.Spec.ExecutionEngine != nil &&
				child.Spec.ExecutionEngine.Mode == seiv1alpha1.ExecutionEngineEvmOnly &&
				child.Spec.ExecutionEngine.EvmOnly != nil &&
				child.Spec.ExecutionEngine.EvmOnly.HttpEnabled != nil &&
				!*child.Spec.ExecutionEngine.EvmOnly.HttpEnabled &&
				child.Spec.Consensus != nil && !child.Spec.Consensus.EvmOnly
		}, name+" carries the network's execution engine")
	}
}

func TestExecutionEngine_NetworkShapes(t *testing.T) {
	ns := makeNamespace(t)
	autobahn := &seiv1alpha1.NetworkConsensusSpec{ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn}, Autobahn: &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID))}}
	evmOnly := &seiv1alpha1.ExecutionEngineSpec{Mode: seiv1alpha1.ExecutionEngineEvmOnly}
	withGovernance := func(period string) *seiv1alpha1.NetworkConsensusSpec {
		return &seiv1alpha1.NetworkConsensusSpec{
			ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
			Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), EvmGovernance: &seiv1alpha1.AutobahnEvmGovernanceSpec{VotingPeriod: period}},
		}
	}
	releaseList := []string{"1.0.5beta upgrade"}
	for i := range 107 {
		releaseList = append(releaseList, fmt.Sprintf("v1.%d.0", i))
	}
	withUpgrades := func(names ...string) *seiv1alpha1.NetworkConsensusSpec {
		c := withGovernance("5m")
		c.Autobahn.EvmGovernance.AppliedUpgrades = names
		return c
	}
	withStaking := func(selfDelegationSei int64, alloc *seiv1alpha1.AutobahnEvmAllocSpec) *seiv1alpha1.NetworkConsensusSpec {
		c := withGovernance("30s")
		c.Autobahn.EvmStaking = &seiv1alpha1.AutobahnEvmStakingSpec{SelfDelegationSei: selfDelegationSei}
		c.Autobahn.EvmAlloc = alloc
		return c
	}
	withAlloc := func(alloc *seiv1alpha1.AutobahnEvmAllocSpec) *seiv1alpha1.NetworkConsensusSpec {
		return &seiv1alpha1.NetworkConsensusSpec{
			ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
			Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), EvmAlloc: alloc},
		}
	}
	operatorFunded := func(sei int64) *seiv1alpha1.AutobahnEvmAllocSpec {
		return &seiv1alpha1.AutobahnEvmAllocSpec{OperatorBalanceSei: new(sei)}
	}
	const evmAccount = "0x00000000000000000000000000000000000000aA"
	cases := []struct {
		name      string
		engine    *seiv1alpha1.ExecutionEngineSpec
		consensus *seiv1alpha1.NetworkConsensusSpec
		errorText string
	}{
		{name: "evm-only-autobahn", engine: evmOnly, consensus: autobahn},
		{name: "evm-only-tendermint", engine: evmOnly, errorText: "executionEngine mode EvmOnly requires consensus engine Autobahn"},
		{name: "typed-default-legacy-true", engine: &seiv1alpha1.ExecutionEngineSpec{Mode: seiv1alpha1.ExecutionEngineDefault},
			consensus: &seiv1alpha1.NetworkConsensusSpec{ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn, EvmOnly: true}, Autobahn: &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID))}},
			errorText: "disagree"},
		{name: "governance-evm-only", engine: evmOnly, consensus: withGovernance("5m")},
		{name: "governance-legacy-evm-only", consensus: func() *seiv1alpha1.NetworkConsensusSpec {
			c := withGovernance("5m")
			c.EvmOnly = true
			return c
		}()},
		{name: "governance-default-engine", consensus: withGovernance("5m"),
			errorText: "consensus.autobahn.evmGovernance requires executionEngine mode EvmOnly"},
		{name: "governance-short-period", engine: evmOnly, consensus: withGovernance("1s"), errorText: "votingPeriod must be between 2s and 720h"},
		{name: "governance-long-period", engine: evmOnly, consensus: withGovernance("721h"), errorText: "votingPeriod must be between 2s and 720h"},
		{name: "governance-applied-upgrades", engine: evmOnly, consensus: withUpgrades("v6.3.0", "v6.4.0+rc1")},
		// sei-chain's release list is over 100 names and holds "1.0.5beta upgrade".
		{name: "governance-full-release-list", engine: evmOnly, consensus: withUpgrades(releaseList...)},
		{name: "governance-repeated-upgrade", engine: evmOnly, consensus: withUpgrades("v6.3.0", "v6.3.0"), errorText: "appliedUpgrades must not repeat a name"},
		{name: "governance-long-upgrade-name", engine: evmOnly, consensus: withUpgrades(strings.Repeat("v", 129)), errorText: "appliedUpgrades"},
		{name: "governance-micro-unit", engine: evmOnly, consensus: withGovernance("5000000µs"), errorText: "votingPeriod"},
		{name: "staking-evm-only", engine: evmOnly, consensus: withStaking(100, operatorFunded(1000))},
		{name: "staking-exactly-funded", engine: evmOnly, consensus: withStaking(100, operatorFunded(100))},
		{name: "staking-without-governance", engine: evmOnly, consensus: func() *seiv1alpha1.NetworkConsensusSpec {
			c := withStaking(100, operatorFunded(1000))
			c.Autobahn.EvmGovernance = nil
			return c
		}(), errorText: "evmStaking requires evmGovernance"},
		{name: "staking-without-alloc", engine: evmOnly, consensus: withStaking(100, nil), errorText: "evmStaking requires evmAlloc.operatorBalanceSei"},
		{name: "staking-underfunded", engine: evmOnly, consensus: withStaking(100, operatorFunded(99)), errorText: "evmStaking requires evmAlloc.operatorBalanceSei"},
		{name: "staking-accounts-only", engine: evmOnly, consensus: withStaking(100, &seiv1alpha1.AutobahnEvmAllocSpec{Accounts: []seiv1alpha1.AutobahnEvmAccount{{Address: evmAccount, BalanceSei: 1000}}}),
			errorText: "evmStaking requires evmAlloc.operatorBalanceSei"},
		{name: "staking-zero-self-delegation", engine: evmOnly, consensus: withStaking(0, operatorFunded(1000)), errorText: "selfDelegationSei"},
		{name: "staking-short-unbonding", engine: evmOnly, consensus: func() *seiv1alpha1.NetworkConsensusSpec {
			c := withStaking(100, operatorFunded(1000))
			c.Autobahn.EvmStaking.UnbondingTime = "500ms"
			return c
		}(), errorText: "unbondingTime must be between 1s and 1281023h"},
		{name: "staking-params", engine: evmOnly, consensus: func() *seiv1alpha1.NetworkConsensusSpec {
			c := withStaking(100, operatorFunded(1000))
			c.Autobahn.EvmStaking.UnbondingTime = "10m"
			c.Autobahn.EvmStaking.MaxValidators = new(int32(4))
			c.Autobahn.EvmStaking.MaxEntries = new(int32(3))
			c.Autobahn.EvmStaking.CreateValidatorEnabled = new(true)
			return c
		}()},
		{name: "staking-max-validators-above-cap", engine: evmOnly, consensus: func() *seiv1alpha1.NetworkConsensusSpec {
			c := withStaking(100, operatorFunded(1000))
			c.Autobahn.EvmStaking.MaxValidators = new(int32(101))
			return c
		}(), errorText: "maxValidators"},
		{name: "alloc-evm-only", engine: evmOnly, consensus: withAlloc(&seiv1alpha1.AutobahnEvmAllocSpec{Accounts: []seiv1alpha1.AutobahnEvmAccount{{Address: evmAccount, BalanceSei: 5}}})},
		{name: "alloc-default-engine", consensus: withAlloc(operatorFunded(1)), errorText: "consensus.autobahn.evmAlloc requires executionEngine mode EvmOnly"},
		{name: "alloc-funds-nothing", engine: evmOnly, consensus: withAlloc(&seiv1alpha1.AutobahnEvmAllocSpec{}), errorText: "evmAlloc must fund an account"},
		{name: "alloc-bad-address", engine: evmOnly, consensus: withAlloc(&seiv1alpha1.AutobahnEvmAllocSpec{Accounts: []seiv1alpha1.AutobahnEvmAccount{{Address: "0x12", BalanceSei: 5}}}), errorText: "address"},
		{name: "alloc-repeated-account", engine: evmOnly, consensus: withAlloc(&seiv1alpha1.AutobahnEvmAllocSpec{Accounts: []seiv1alpha1.AutobahnEvmAccount{{Address: evmAccount, BalanceSei: 5}, {Address: evmAccount, BalanceSei: 6}}}),
			errorText: "Duplicate value"},
		{name: "epoch-length-default-engine", consensus: func() *seiv1alpha1.NetworkConsensusSpec {
			c := withAlloc(nil)
			c.Autobahn.EpochLength = new(int64(200))
			return c
		}()},
		{name: "epoch-length-zero", engine: evmOnly, consensus: func() *seiv1alpha1.NetworkConsensusSpec {
			c := withAlloc(nil)
			c.Autobahn.EpochLength = new(int64(0))
			return c
		}(), errorText: "epochLength"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			network := fixtures.NewNetwork(ns, "engine-"+tc.name)
			network.Spec.Consensus = tc.consensus
			network.Spec.ExecutionEngine = tc.engine
			err := testCli.Create(testCtx, network)
			if tc.errorText == "" {
				g.Expect(err).NotTo(HaveOccurred())
				return
			}
			g.Expect(err).To(HaveOccurred())
			g.Expect(err.Error()).To(ContainSubstring(tc.errorText))
		})
	}

	g := NewWithT(t)
	network := fixtures.NewNetwork(ns, "engine-immutable")
	network.Spec.Consensus = autobahn
	g.Expect(testCli.Create(testCtx, network)).To(Succeed())
	err := updateNetworkWithRetry(t, client.ObjectKeyFromObject(network), func(cur *seiv1alpha1.SeiNetwork) {
		cur.Spec.ExecutionEngine = evmOnly
	})
	g.Expect(err).To(HaveOccurred())
	g.Expect(err.Error()).To(ContainSubstring("is create-only"))
}

func TestConsensus_NetworkShapes(t *testing.T) {
	ns := makeNamespace(t)
	one := int64(1)
	zero := int64(0)
	overCap := int64(2001)
	cases := []struct {
		name      string
		consensus *seiv1alpha1.NetworkConsensusSpec
		errorText string
	}{
		{name: "omitted"},
		{name: "autobahn", consensus: &seiv1alpha1.NetworkConsensusSpec{ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn}, Autobahn: &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID))}}},
		{name: "autobahn-without-settings", consensus: &seiv1alpha1.NetworkConsensusSpec{ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn}},
			errorText: "engine Autobahn requires autobahn.evmChainId"},
		{name: "autobahn-zero-chain-id", consensus: &seiv1alpha1.NetworkConsensusSpec{
			ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
			Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{BlockInterval: "1s"},
		}, errorText: "autobahn.evmChainId is required"},
		{name: "autobahn-chain-id-over-max", consensus: &seiv1alpha1.NetworkConsensusSpec{
			ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
			Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(1 << 53))},
		}, errorText: "evmChainId"},
		{name: "tendermint-evm-only", consensus: &seiv1alpha1.NetworkConsensusSpec{ConsensusSpec: seiv1alpha1.ConsensusSpec{EvmOnly: true}}, errorText: "evmOnly requires engine Autobahn"},
		{name: "autobahn-knobs", consensus: &seiv1alpha1.NetworkConsensusSpec{
			ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
			Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), BlockInterval: "250ms", MaxTxsPerBlock: &one},
		}},
		{name: "tendermint-knobs", consensus: &seiv1alpha1.NetworkConsensusSpec{
			Autobahn: &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), BlockInterval: "250ms"},
		}, errorText: "autobahn settings require engine Autobahn"},
		{name: "bad-interval", consensus: &seiv1alpha1.NetworkConsensusSpec{
			ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
			Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), BlockInterval: "400"},
		}, errorText: "blockInterval"},
		{name: "zero-interval", consensus: &seiv1alpha1.NetworkConsensusSpec{
			ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
			Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), BlockInterval: "0s"},
		}, errorText: "blockInterval must be a positive duration"},
		{name: "zero-composite-interval", consensus: &seiv1alpha1.NetworkConsensusSpec{
			ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
			Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), BlockInterval: "0h0m0s"},
		}, errorText: "blockInterval must be a positive duration"},
		{name: "fractional-interval", consensus: &seiv1alpha1.NetworkConsensusSpec{
			ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
			Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), BlockInterval: "1.5s"},
		}},
		{name: "zero-max-txs", consensus: &seiv1alpha1.NetworkConsensusSpec{
			ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
			Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), MaxTxsPerBlock: &zero},
		}, errorText: "maxTxsPerBlock"},
		{name: "over-cap-max-txs", consensus: &seiv1alpha1.NetworkConsensusSpec{
			ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
			Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), MaxTxsPerBlock: &overCap},
		}, errorText: "maxTxsPerBlock"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			network := fixtures.NewNetwork(ns, "shape-"+tc.name)
			network.Spec.Consensus = tc.consensus
			err := testCli.Create(testCtx, network)
			if tc.errorText == "" {
				g.Expect(err).NotTo(HaveOccurred())
				return
			}
			g.Expect(err).To(HaveOccurred())
			g.Expect(err.Error()).To(ContainSubstring(tc.errorText))
		})
	}
}

func TestConsensus_NetworkEffectiveValueCreateOnly(t *testing.T) {
	g := NewWithT(t)
	ns := makeNamespace(t)

	network := fixtures.NewNetwork(ns, "consensus-immutable")
	g.Expect(testCli.Create(testCtx, network)).To(Succeed())
	key := client.ObjectKeyFromObject(network)

	g.Expect(updateNetworkWithRetry(t, key, func(cur *seiv1alpha1.SeiNetwork) {
		cur.Spec.Consensus = &seiv1alpha1.NetworkConsensusSpec{ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineTendermint}}
	})).To(Succeed(), "making the default explicit is not a change")

	err := updateNetworkWithRetry(t, key, func(cur *seiv1alpha1.SeiNetwork) {
		cur.Spec.Consensus = &seiv1alpha1.NetworkConsensusSpec{ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn}, Autobahn: &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID))}}
	})
	g.Expect(err).To(HaveOccurred())
	g.Expect(err.Error()).To(ContainSubstring("spec.consensus.engine is create-only"))
}

// The autobahn knobs are in the ceremony artifact every node already holds:
// changing, adding or dropping the block is rejected after creation.
func TestConsensus_AutobahnKnobsCreateOnly(t *testing.T) {
	g := NewWithT(t)
	ns := makeNamespace(t)

	network := fixtures.NewNetwork(ns, "autobahn-knobs-immutable")
	network.Spec.Consensus = &seiv1alpha1.NetworkConsensusSpec{
		ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
		Autobahn:      &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), BlockInterval: "1s"},
	}
	g.Expect(testCli.Create(testCtx, network)).To(Succeed())
	key := client.ObjectKeyFromObject(network)

	for name, mutate := range map[string]func(*seiv1alpha1.SeiNetwork){
		"change": func(cur *seiv1alpha1.SeiNetwork) { cur.Spec.Consensus.Autobahn.BlockInterval = "2s" },
		"chain-id": func(cur *seiv1alpha1.SeiNetwork) {
			cur.Spec.Consensus.Autobahn.EvmChainID = new(int64(testEvmChainID + 1))
		},
		"add":   func(cur *seiv1alpha1.SeiNetwork) { v := true; cur.Spec.Consensus.Autobahn.AllowEmptyBlocks = &v },
		"proxy": func(cur *seiv1alpha1.SeiNetwork) { v := false; cur.Spec.Consensus.Autobahn.EnableEvmProxy = &v },
		"governance": func(cur *seiv1alpha1.SeiNetwork) {
			cur.Spec.Consensus.Autobahn.EvmGovernance = &seiv1alpha1.AutobahnEvmGovernanceSpec{VotingPeriod: "5m"}
		},
		"drop": func(cur *seiv1alpha1.SeiNetwork) { cur.Spec.Consensus.Autobahn = nil },
	} {
		err := updateNetworkWithRetry(t, key, mutate)
		g.Expect(err).To(HaveOccurred(), name)
		g.Expect(err.Error()).To(ContainSubstring("spec.consensus.autobahn is create-only"), name)
	}

}

// appliedUpgrades is ordered (its last name is the chain's LastApplied), so a
// reorder alone is a change the create-only rule must reject.
func TestConsensus_AppliedUpgradesReorderIsCreateOnly(t *testing.T) {
	g := NewWithT(t)
	ns := makeNamespace(t)
	network := fixtures.NewNetwork(ns, "applied-upgrades-reorder")
	network.Spec.ExecutionEngine = &seiv1alpha1.ExecutionEngineSpec{Mode: seiv1alpha1.ExecutionEngineEvmOnly}
	network.Spec.Consensus = &seiv1alpha1.NetworkConsensusSpec{
		ConsensusSpec: seiv1alpha1.ConsensusSpec{Engine: seiv1alpha1.ConsensusEngineAutobahn},
		Autobahn: &seiv1alpha1.AutobahnCeremonySpec{EvmChainID: new(int64(testEvmChainID)), EvmGovernance: &seiv1alpha1.AutobahnEvmGovernanceSpec{
			VotingPeriod: "5m", AppliedUpgrades: []string{"v1", "v2"},
		}},
	}
	g.Expect(testCli.Create(testCtx, network)).To(Succeed())
	err := updateNetworkWithRetry(t, client.ObjectKeyFromObject(network), func(cur *seiv1alpha1.SeiNetwork) {
		cur.Spec.Consensus.Autobahn.EvmGovernance.AppliedUpgrades = []string{"v2", "v1"}
	})
	g.Expect(err).To(HaveOccurred())
	g.Expect(err.Error()).To(ContainSubstring("spec.consensus.autobahn is create-only"))
}
