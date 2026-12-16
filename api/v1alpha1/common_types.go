package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

// PeerSource is a union type — exactly one field must be set.
// +kubebuilder:validation:XValidation:rule="(has(self.ec2Tags) ? 1 : 0) + (has(self.static) ? 1 : 0) + (has(self.label) ? 1 : 0) == 1",message="exactly one of ec2Tags, static, or label must be set"
type PeerSource struct {
	// EC2Tags discovers peers by querying EC2 for running instances
	// matching the specified tags.
	// +optional
	EC2Tags *EC2TagsPeerSource `json:"ec2Tags,omitempty"`

	// Static provides a fixed list of peer addresses.
	// +optional
	Static *StaticPeerSource `json:"static,omitempty"`

	// Label discovers peers by selecting SeiNode resources via
	// Kubernetes labels. The controller resolves matching nodes to
	// stable headless Service DNS names and tracks them in
	// status.resolvedPeers. The sidecar queries each for its
	// Tendermint node ID at task execution time.
	// +optional
	Label *LabelPeerSource `json:"label,omitempty"`
}

// LabelPeerSource discovers peers by selecting SeiNode resources via
// Kubernetes labels. The controller resolves matching nodes to their
// headless Service DNS names ({name}-0.{name}.{namespace}.svc.cluster.local)
// and writes them to status.resolvedPeers on every reconcile.
//
// Controller-managed labels available on every SeiNode owned by a SeiNetwork:
//   - sei.io/chain — from .spec.genesis.chainId
//   - sei.io/seinetwork — owning SeiNetwork name (canonical key; controller
//     CR-selection matches on this)
//   - sei.io/seinetwork-ordinal — replica index (canonical key)
//   - sei.io/nodedeployment — owning SeiNetwork name (frozen selector key,
//     still stamped for selector continuity with external consumers)
//   - sei.io/nodedeployment-ordinal — replica index (frozen selector key)
//   - sei.io/role — always "validator" (a SeiNetwork is a validator pool)
//
// These reserved keys are always controller-stamped. (There is no
// sei.io/revision label — it was removed with the rollout state machine.)
type LabelPeerSource struct {
	// Selector is a set of key-value label pairs. SeiNode resources
	// matching ALL labels are included as peers.
	// +kubebuilder:validation:MinProperties=1
	Selector map[string]string `json:"selector"`

	// Namespace restricts discovery to a specific namespace.
	// When empty, defaults to the namespace of the discovering node.
	// +optional
	Namespace string `json:"namespace,omitempty"`
}

// EC2TagsPeerSource discovers peers via EC2 tag filters in a specific region.
// node_id comes from the sei.io/node-id tag, not verified against the live peer;
// a forged tag is rejected at the CometBFT handshake (degrades connectivity,
// can't impersonate). Verify live if EC2Tags gets a real consumer.
type EC2TagsPeerSource struct {
	// Region is the AWS region to query for EC2 instances.
	// +kubebuilder:validation:MinLength=1
	Region string `json:"region"`

	// Tags are the EC2 instance tags to filter on.
	// +kubebuilder:validation:MinProperties=1
	Tags map[string]string `json:"tags"`
}

// StaticPeerSource provides a fixed list of peer addresses.
type StaticPeerSource struct {
	// Addresses is a list of peer addresses in "nodeId@host:port" format.
	// +kubebuilder:validation:MinItems=1
	Addresses []string `json:"addresses"`
}

// SnapshotSource identifies where to obtain a chain snapshot and how to
// configure the node after restore. Exactly one source variant must be set.
// +kubebuilder:validation:XValidation:rule="(has(self.s3) ? 1 : 0) + (has(self.stateSync) ? 1 : 0) == 1",message="exactly one of s3 or stateSync must be set"
type SnapshotSource struct {
	// S3 downloads a snapshot archive from an S3 bucket.
	// +optional
	S3 *S3SnapshotSource `json:"s3,omitempty"`

	// StateSync fetches snapshot chunks from peers via Tendermint state sync.
	// +optional
	StateSync *StateSyncSource `json:"stateSync,omitempty"`

	// TrustPeriod is the window during which the snapshot's block validators
	// are considered trustworthy. Must be long enough to cover the age of
	// the snapshot (e.g. "9999h0m0s" for old S3 snapshots).
	// +optional
	TrustPeriod string `json:"trustPeriod,omitempty"`

	// RpcServers declares the CometBFT rpc-servers used as light-client
	// witnesses (trust-point acquisition and verification), replacing the
	// controller-level canonical-syncer registry: when set, the registry is
	// not consulted for this node. It applies to both source variants — s3
	// restore verifies its trust point against the same witnesses state sync
	// does. Witnesses are not snapshot providers: snapshot chunks are
	// delivered over p2p by snapshot-serving peers, and at least one peer must
	// already have produced a snapshot for the bootstrap to succeed.
	//
	// Endpoints are bare host:port (no scheme), matching the registry shape;
	// unlike registry entries they are shape-validated at admission (IPv6
	// literals are not supported). Shape is the only validation: each endpoint
	// must serve this chain's CometBFT RPC — a wrong-chain or unreachable
	// endpoint passes admission and fails at runtime in the sidecar's
	// state-sync configure step (a wrong-chain witness yields a wrong-chain
	// trust point). Editing this field does not retarget an in-flight plan; it
	// takes effect on the next plan build.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MinItems=2
	// +kubebuilder:validation:items:Pattern=`^[^\s:/,]+:[0-9]{1,5}$`
	RpcServers []string `json:"rpcServers,omitempty"`

	// BackfillBlocks is the number of historical blocks to fetch from peers
	// after snapshot restore.
	// +optional
	BackfillBlocks int64 `json:"backfillBlocks,omitempty"`
}

// S3SnapshotSource configures snapshot download from the platform
// snapshot bucket. The sidecar resolves objects under
// {SEI_SNAPSHOT_BUCKET}/{chainID}/state-sync/ and selects the latest
// snapshot via latest.txt.
type S3SnapshotSource struct {
	// TargetHeight selects the highest available snapshot at or below this height.
	// +kubebuilder:validation:Minimum=1
	TargetHeight int64 `json:"targetHeight"`
}

// StateSyncSource enables Tendermint state sync, which fetches snapshot
// chunks from peers on the p2p network. The controller manages trust
// height and RPC server configuration automatically.
type StateSyncSource struct{}

// SnapshotGenerationConfig configures snapshot generation. One or more snapshot
// modes may be enabled by setting the corresponding sub-struct. A mode sub-struct
// being absent means that snapshot type is not produced. An empty
// SnapshotGenerationConfig (no sub-struct set) is rejected by the planner as a
// likely user typo.
type SnapshotGenerationConfig struct {
	// Tendermint configures Tendermint state-sync snapshot generation.
	// +optional
	Tendermint *TendermintSnapshotGenerationConfig `json:"tendermint,omitempty"`
}

// TendermintSnapshotGenerationConfig configures a node to produce Tendermint
// state-sync snapshots. The controller sets archival pruning and a
// system-default snapshot-interval in app.toml. Snapshots are written to the
// node's data volume.
type TendermintSnapshotGenerationConfig struct {
	// KeepRecent is the number of recent snapshots to retain on disk.
	// When Publish is set, must be at least 2 so the upload algorithm can
	// select the second-to-latest completed snapshot. Otherwise must be at
	// least 1.
	// +kubebuilder:validation:Minimum=1
	KeepRecent int32 `json:"keepRecent"`

	// Publish, when set, causes the sidecar to upload completed snapshots
	// to {SEI_SNAPSHOT_BUCKET}/{chainID}/. Absence means snapshots are kept
	// on disk only and are not uploaded.
	// +optional
	Publish *TendermintSnapshotPublishConfig `json:"publish,omitempty"`
}

// TendermintSnapshotPublishConfig configures how completed Tendermint
// snapshots are uploaded. Currently an empty struct — its presence on
// TendermintSnapshotGenerationConfig enables upload to the platform
// snapshot bucket. Fields may be added here in the future (e.g., bucket
// override, prefix) without a breaking change.
type TendermintSnapshotPublishConfig struct{}

// FreezeSpec holds a node at a block height. The node executes through
// Height-1, then stops while it continues to serve query RPC. seid refuses to
// freeze a validator, so only the non-consensus modes carry this sub-spec.
//
// Which history the node serves follows from its mode. Pruning happens at
// commit, so a stopped node stops pruning: a frozen full node serves only the
// window it had retained, while a frozen archive node serves every block below
// the freeze height.
type FreezeSpec struct {
	// Height is the block height at which the node stops executing; the node
	// serves blocks through Height-1. Immutable: the node has already stopped,
	// so lowering the height cannot un-execute and raising it would resume a
	// node that is read-only by contract. Replace the node to change it.
	//
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="height is immutable"
	Height int64 `json:"height"`
}

// SidecarConfig configures the sei-sidecar container.
type SidecarConfig struct {
	// Image overrides the sidecar container image for this node, in place of the
	// platform config's images.sidecar. Prefer leaving it unset so one value
	// governs the whole cell.
	//
	// The controller renders no command for the sidecar container, so the image's
	// entrypoint is the command. An image whose entrypoint does not match what
	// the controller expects fails quietly rather than loudly: the container
	// exits 0 and restarts while seid waits on /v0/healthz behind a startup
	// probe that tolerates roughly five days. Pin only to debug, and only to an
	// image built alongside the running controller.
	// +optional
	Image string `json:"image,omitempty"`

	// Port is the HTTP port the sidecar listens on.
	// +optional
	// +kubebuilder:default=7777
	Port int32 `json:"port,omitempty"`

	// Resources defines CPU/memory requests and limits for the sidecar container.
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`
}

// ConfigValue supplies a typed value at a dotted TOML path in a config file.
type ConfigValue struct {
	// FileName names the config file, for example config.toml or app.toml.
	// Only config.toml and app.toml have a controller-generated base. Removing
	// an entry for any other file leaves its key in place on disk.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_-]+\.toml$`
	FileName string `json:"fileName"`

	// Key is a dotted TOML path, for example evm.enable.
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=256
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`
	Key string `json:"key"`

	// Value preserves the JSON type for the TOML merge. Scalars, arrays, and
	// tables are accepted. A value is required; explicit null is rejected.
	// A nested null is admitted by the schema but rejected at plan-build because
	// it has no TOML representation. Integers outside int64 range fall back to
	// float64 and may lose precision; numbers outside float64 range are rejected
	// at plan-build.
	Value apiextensionsv1.JSON `json:"value"`
}

// NodeIsolation controls whether a Sei pod may share a worker node.
// +kubebuilder:validation:Enum=Shared;Dedicated
type NodeIsolation string

const (
	NodeIsolationShared    NodeIsolation = "Shared"
	NodeIsolationDedicated NodeIsolation = "Dedicated"
)

// SchedulingConfig configures scheduling for a SeiNode or SeiNetwork.
type SchedulingConfig struct {
	// NodeIsolation requests shared or single-tenant worker-node placement.
	// There is deliberately no schema default: an unset field must remain unset
	// on reads so existing SeiNodes retain their legacy annotation fallback.
	// The controller resolves an unset value to Shared after that fallback.
	// +optional
	NodeIsolation NodeIsolation `json:"nodeIsolation,omitempty"`

	// NodePool places the pod on this Karpenter NodePool instead of the one the
	// app-config names for the node's mode. It must be listed in the app-config's
	// scheduling.selectableNodepools, unless the node's pod already runs on it.
	// Changing it on a running node rolls the pod the way an image change does,
	// paced by the drift update budget.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	NodePool string `json:"nodePool,omitempty"`
}

// ConsensusEngine selects the consensus engine seid runs.
// +kubebuilder:validation:Enum=Tendermint;Autobahn
type ConsensusEngine string

const (
	ConsensusEngineTendermint ConsensusEngine = "Tendermint"
	ConsensusEngineAutobahn   ConsensusEngine = "Autobahn"
)

// ConsensusSpec selects the consensus engine and the application it drives.
// It is create-only on both Kinds: the engine is baked into the ceremony's
// artifact and the node's home directory.
// +kubebuilder:validation:XValidation:rule="!(has(self.evmOnly) && self.evmOnly) || (has(self.engine) && self.engine == 'Autobahn')",message="evmOnly requires engine Autobahn: the EVM-only executor runs only under Autobahn consensus"
type ConsensusSpec struct {
	// Engine is the consensus engine. Tendermint when omitted. Autobahn makes the
	// genesis ceremony generate autobahn.json from every validator's identity and
	// points config.toml's autobahn-config-file at it on validators and followers.
	// +optional
	Engine ConsensusEngine `json:"engine,omitempty"`

	// EvmOnly replaces the ABCI application with the EVM-only executor, which
	// signs for spec.consensus.autobahn.evmChainId. It requires engine Autobahn
	// and is rejected on a seed. The node serves only the EVM JSON-RPC listener
	// on 8545: CometBFT RPC, REST and gRPC are off, no cosmos-exporter is
	// attached, and Ready proves that listener answers, not sync distance.
	//
	// Deprecated: EVM-only is an execution engine, not a consensus setting. Set
	// spec.executionEngine.mode to EvmOnly instead; this field is still honored
	// when spec.executionEngine is absent, and must agree with it when both are
	// set.
	// +optional
	EvmOnly bool `json:"evmOnly,omitempty"`
}

// ExecutionEngineMode names the application seid runs under consensus.
// +kubebuilder:validation:Enum=Default;EvmOnly
type ExecutionEngineMode string

const (
	// ExecutionEngineDefault is the full Cosmos SDK application with its
	// CometBFT RPC, REST, gRPC and (mode permitting) EVM JSON-RPC listeners.
	ExecutionEngineDefault ExecutionEngineMode = "Default"
	// ExecutionEngineEvmOnly is the EVM-only executor: the node serves only the
	// EVM JSON-RPC listener and requires engine Autobahn.
	ExecutionEngineEvmOnly ExecutionEngineMode = "EvmOnly"
)

// ExecutionEngineSpec selects the application seid runs. Create-only on its
// effective value on both Kinds: the application is baked into the node's home
// directory. It supersedes ConsensusSpec.EvmOnly; when both are set they must
// agree, and the controller reads this field.
// +kubebuilder:validation:XValidation:rule="!has(self.evmOnly) || (has(self.mode) && self.mode == 'EvmOnly')",message="evmOnly settings require mode EvmOnly"
type ExecutionEngineSpec struct {
	// Mode is the execution engine. Default when omitted.
	// +optional
	Mode ExecutionEngineMode `json:"mode,omitempty"`

	// EvmOnly tunes the EVM-only executor. Only valid with mode EvmOnly.
	// +optional
	EvmOnly *EvmOnlyExecutionSpec `json:"evmOnly,omitempty"`
}

// EvmOnlyExecutionSpec is the operator-settable slice of the EVM-only
// executor's configuration. The controller owns evm.http_enabled in app.toml
// for this mode, so it is set here rather than through configValues or
// overrides.
type EvmOnlyExecutionSpec struct {
	// HttpEnabled opens the EVM JSON-RPC HTTP listener on 8545. Default true:
	// the listener is the node's only RPC surface, and a validator-mode base
	// config would otherwise leave it closed. When false the node publishes no
	// EVM endpoint and its readiness falls back to the P2P transport being
	// bound. Create-only.
	// +optional
	HttpEnabled *bool `json:"httpEnabled,omitempty"`
}

// EffectiveMode returns the mode an empty spec resolves to.
func (e ExecutionEngineSpec) EffectiveMode() ExecutionEngineMode {
	if e.Mode == "" {
		return ExecutionEngineDefault
	}
	return e.Mode
}

// IsEvmOnly reports whether the effective mode is EvmOnly.
func (e ExecutionEngineSpec) IsEvmOnly() bool {
	return e.EffectiveMode() == ExecutionEngineEvmOnly
}

// EvmHTTPEnabled reports whether the EVM-only executor opens its HTTP
// listener: true unless evmOnly.httpEnabled is explicitly false. Meaningful
// only when IsEvmOnly; the Default engine's listeners follow the node mode.
func (e ExecutionEngineSpec) EvmHTTPEnabled() bool {
	if e.EvmOnly == nil || e.EvmOnly.HttpEnabled == nil {
		return true
	}
	return *e.EvmOnly.HttpEnabled
}

// ResolveExecutionEngine returns the engine a spec runs, preferring the typed
// field and falling back to the deprecated consensus.evmOnly bool. The result
// is normalized: Mode is always set, and EvmOnly carries the effective
// httpEnabled when the mode is EvmOnly.
func ResolveExecutionEngine(engine *ExecutionEngineSpec, consensus *ConsensusSpec) ExecutionEngineSpec {
	if engine == nil {
		if !consensus.IsEvmOnly() {
			return ExecutionEngineSpec{Mode: ExecutionEngineDefault}
		}
		engine = &ExecutionEngineSpec{Mode: ExecutionEngineEvmOnly}
	}
	out := ExecutionEngineSpec{Mode: engine.EffectiveMode()}
	if out.Mode == ExecutionEngineEvmOnly {
		http := engine.EvmHTTPEnabled()
		out.EvmOnly = &EvmOnlyExecutionSpec{HttpEnabled: &http}
	}
	return out
}

// AutobahnCeremonySpec is the operator-settable slice of the ceremony's
// autobahn.json. EvmChainID is required; every other field replaces one value
// gen-autobahn-config writes with its default flags, and an omitted one keeps
// that default. Every validator and follower reads the same artifact, so these
// are network-wide and create-only.
// +kubebuilder:validation:XValidation:rule="has(self.evmChainId)",message="autobahn.evmChainId is required: the ceremony's autobahn.json has no default EVM chain ID"
// +kubebuilder:validation:XValidation:rule="!has(self.blockInterval) || duration(self.blockInterval) > duration('0s')",message="blockInterval must be a positive duration"
// +kubebuilder:validation:XValidation:rule="!has(self.evmStaking) || has(self.evmGovernance)",message="evmStaking requires evmGovernance: staking's bonded set is the electorate gov weighs votes by"
// +kubebuilder:validation:XValidation:rule="!has(self.evmStaking) || (has(self.evmAlloc) && has(self.evmAlloc.operatorBalanceSei) && self.evmAlloc.operatorBalanceSei >= self.evmStaking.selfDelegationSei)",message="evmStaking requires evmAlloc.operatorBalanceSei of at least selfDelegationSei: each operator pays its self-delegation from its genesis balance"
type AutobahnCeremonySpec struct {
	// BlockInterval is autobahn.json block_interval, a Go duration string such
	// as 400ms (the gen-autobahn-config default). Must be positive.
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`
	// +optional
	BlockInterval string `json:"blockInterval,omitempty"`

	// AllowEmptyBlocks is autobahn.json allow_empty_blocks. Default false: the
	// chain sits at its last height until a transaction arrives, so an idle
	// Autobahn network at height 0 is healthy, not stuck.
	// +optional
	AllowEmptyBlocks *bool `json:"allowEmptyBlocks,omitempty"`

	// MaxTxsPerBlock is autobahn.json max_txs_per_block. Default 2000, which is
	// also the protocol ceiling (autobahn/types.MaxTxsPerBlock): the producer
	// clamps any larger value to 2000, so only lowering it has an effect.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=2000
	// +optional
	MaxTxsPerBlock *int64 `json:"maxTxsPerBlock,omitempty"`

	// EnableEvmProxy is autobahn.json enable_evm_proxy. Default true: a
	// validator forwards each EVM transaction to the validator that owns the
	// sender's mempool shard. False sequences it locally instead, the mode
	// benchmarked against the forwarding hop. Omitted leaves the key out of the
	// artifact so seid applies its own default.
	// +optional
	EnableEvmProxy *bool `json:"enableEvmProxy,omitempty"`

	// EvmChainID is autobahn.json evm_chain_id, the EIP-155 chain ID the EVM-only
	// executor signs and serves. seid requires the key on every Autobahn chain
	// but reads it only under EVM-only; with the Cosmos application, the EVM
	// chain ID still derives from spec.genesis.chainId and this value has no
	// effect. Required, with no default: use one no other chain uses.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=9007199254740991
	// +optional
	EvmChainID *int64 `json:"evmChainId,omitempty"`

	// EvmGovernance writes autobahn.json evm_governance, enabling the EVM-only
	// gov and upgrade precompiles so the chain can upgrade by proposal. Each
	// validator's evm_voter is the EVM address of its ceremony-generated
	// operator key (the "validator" key in its test keyring), which is what
	// signs its votes. Omitted leaves governance off. Requires executionEngine
	// mode EvmOnly. Create-only, like the rest of this block.
	// +optional
	EvmGovernance *AutobahnEvmGovernanceSpec `json:"evmGovernance,omitempty"`

	// EvmStaking writes autobahn.json evm_staking and an evm_stake for every
	// validator, enabling the EVM-only staking precompile, whose bonded set
	// becomes the committee and gov's electorate. Each validator's operator is
	// its evm_voter address, which self-delegates from its evm_alloc balance.
	// Requires evmGovernance and an evmAlloc.operatorBalanceSei that covers the
	// self-delegation. Omitted leaves staking off.
	// +optional
	EvmStaking *AutobahnEvmStakingSpec `json:"evmStaking,omitempty"`

	// EvmAlloc writes autobahn.json evm_alloc, the EVM accounts funded at
	// genesis; every other account starts empty. seid's EVM-only executor
	// refuses to start a chain whose alloc funds no account. Omitted writes no
	// evm_alloc. Requires executionEngine mode EvmOnly.
	// +optional
	EvmAlloc *AutobahnEvmAllocSpec `json:"evmAlloc,omitempty"`

	// EpochLength is genesis.json autobahn.epoch_length, the road blocks in an
	// Autobahn epoch. Staking applies staged delegations and committee changes
	// at epoch ends. Omitted keeps seid's default of 108000.
	// +kubebuilder:validation:Minimum=1
	// +optional
	EpochLength *int64 `json:"epochLength,omitempty"`
}

// AutobahnEvmStakingSpec is evm_staking and the stake each validator starts
// with. selfDelegationSei is what gen-autobahn-config's
// --evm-staking-self-delegation-sei sets, with a 1 SEI minimum
// self-delegation; every other field replaces one staking precompile default,
// and an omitted one keeps it.
// +kubebuilder:validation:XValidation:rule="!has(self.unbondingTime) || (duration(self.unbondingTime) >= duration('1s') && duration(self.unbondingTime) <= duration('1281023h'))",message="unbondingTime must be between 1s and 1281023h"
type AutobahnEvmStakingSpec struct {
	// SelfDelegationSei is the whole SEI each validator's operator
	// self-delegates at genesis.
	// +kubebuilder:validation:Minimum=1
	// +required
	SelfDelegationSei int64 `json:"selfDelegationSei"`

	// UnbondingTime is how long an undelegation takes to return its stake, a
	// Go duration string such as 10m. Default 504h (21 days).
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(ns|us|ms|s|m|h))+$`
	// +optional
	UnbondingTime string `json:"unbondingTime,omitempty"`

	// MaxValidators is the size of the bonded set. It must cover the
	// network's replicas, since every genesis validator must bond. Default 35.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +optional
	MaxValidators *int32 `json:"maxValidators,omitempty"`

	// MaxEntries caps the pending unbonding and redelegation entries per
	// delegator and validator pair. Default 7.
	// +kubebuilder:validation:Minimum=1
	// +optional
	MaxEntries *int32 `json:"maxEntries,omitempty"`

	// CreateValidatorEnabled lets the staking precompile's createValidator
	// accept calls from the first block. Default false. Nodes dial only the
	// validators in the ceremony's autobahn.json, so a validator created this
	// way never votes; keep its stake well under a third of the total, or the
	// chain halts once it joins the committee.
	// +optional
	CreateValidatorEnabled *bool `json:"createValidatorEnabled,omitempty"`
}

// AutobahnEvmAllocSpec is evm_alloc: a balance for every validator's operator
// key and for each listed account. It must fund at least one account.
// +kubebuilder:validation:XValidation:rule="has(self.operatorBalanceSei) || (has(self.accounts) && size(self.accounts) > 0)",message="evmAlloc must fund an account: set operatorBalanceSei or accounts"
type AutobahnEvmAllocSpec struct {
	// OperatorBalanceSei is the whole SEI each validator's operator key (its
	// evm_voter address) starts with. With evmStaking it pays the
	// self-delegation, and the rest pays for the operator's transactions.
	// +kubebuilder:validation:Minimum=1
	// +optional
	OperatorBalanceSei *int64 `json:"operatorBalanceSei,omitempty"`

	// Accounts are further EVM accounts and their genesis balances. None may
	// be a validator's operator key.
	// +kubebuilder:validation:MaxItems=256
	// +listType=map
	// +listMapKey=address
	// +optional
	Accounts []AutobahnEvmAccount `json:"accounts,omitempty"`
}

// AutobahnEvmAccount is one evm_alloc account.
type AutobahnEvmAccount struct {
	// Address is the account's 0x-prefixed EVM address.
	// +kubebuilder:validation:Pattern=`^0x[0-9a-fA-F]{40}$`
	// +required
	Address string `json:"address"`

	// BalanceSei is the whole SEI the account starts with.
	// +kubebuilder:validation:Minimum=1
	// +required
	BalanceSei int64 `json:"balanceSei"`
}

// AutobahnEvmGovernanceSpec is what gen-autobahn-config's
// --evm-governance-voting-period and --evm-governance-starting-proposal-id
// set: x/gov's default params, with votingPeriod as the voting and deposit
// period and half of it as the expedited voting period.
// +kubebuilder:validation:XValidation:rule="duration(self.votingPeriod) >= duration('2s') && duration(self.votingPeriod) <= duration('720h')",message="votingPeriod must be between 2s and 720h"
type AutobahnEvmGovernanceSpec struct {
	// VotingPeriod is the proposal voting and deposit period, a Go duration
	// string such as 5m. Between 2s and 720h.
	// +kubebuilder:validation:Pattern=`^([0-9]+(\.[0-9]+)?(ns|us|ms|s|m|h))+$`
	// +required
	VotingPeriod string `json:"votingPeriod"`

	// StartingProposalID is the id of the first proposal, so ids can continue
	// past another chain's. Omitted starts at 1.
	// +kubebuilder:validation:Minimum=1
	// +optional
	StartingProposalID *int64 `json:"startingProposalId,omitempty"`

	// AppliedUpgrades is autobahn.json evm_governance.applied_upgrades, the
	// upgrades the chain starts past; proposals naming them are rejected. Set it
	// to the starting seid image's full release list (sei-chain
	// app/upgradenames/tags), in order. Omitted or partial, a proposal can name
	// an upgrade the binary already handles, which halts every validator.
	// +kubebuilder:validation:MaxItems=256
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=128
	// +kubebuilder:validation:XValidation:rule="self.all(x, self.exists_one(y, y == x))",message="appliedUpgrades must not repeat a name"
	// +listType=atomic
	// +optional
	AppliedUpgrades []string `json:"appliedUpgrades,omitempty"`
}

// NetworkConsensusSpec is ConsensusSpec plus the ceremony inputs only a
// SeiNetwork can carry: a SeiNode consumes the ceremony's autobahn.json, it
// never generates one.
// +kubebuilder:validation:XValidation:rule="!has(self.autobahn) || (has(self.engine) && self.engine == 'Autobahn')",message="autobahn settings require engine Autobahn: they are written into the ceremony's autobahn.json, which only an Autobahn ceremony produces"
// +kubebuilder:validation:XValidation:rule="has(self.autobahn) || !(has(self.engine) && self.engine == 'Autobahn')",message="engine Autobahn requires autobahn.evmChainId: the ceremony's autobahn.json has no default EVM chain ID"
type NetworkConsensusSpec struct {
	ConsensusSpec `json:",inline"`

	// Autobahn sets the autobahn.json the genesis ceremony writes. Required
	// with engine Autobahn, for its evmChainId. Create-only.
	// +optional
	Autobahn *AutobahnCeremonySpec `json:"autobahn,omitempty"`
}

// Node returns the per-node slice of the spec, the shape every validator child
// carries; nil for a nil spec.
func (n *NetworkConsensusSpec) Node() *ConsensusSpec {
	if n == nil {
		return nil
	}
	return n.ConsensusSpec.DeepCopy()
}

// IsAutobahn reports whether the effective engine is Autobahn; false for nil.
func (n *NetworkConsensusSpec) IsAutobahn() bool {
	return n != nil && n.ConsensusSpec.IsAutobahn()
}

// EffectiveEngine returns the engine the network runs; Tendermint for nil.
func (n *NetworkConsensusSpec) EffectiveEngine() ConsensusEngine {
	if n == nil {
		return ConsensusEngineTendermint
	}
	return n.ConsensusSpec.EffectiveEngine()
}

// AutobahnSettings returns the ceremony overrides; nil when none are set.
func (n *NetworkConsensusSpec) AutobahnSettings() *AutobahnCeremonySpec {
	if n == nil {
		return nil
	}
	return n.Autobahn
}

// CommitsOnDemand reports whether the network commits blocks only when
// transactions arrive, so an unchanging height is idleness rather than a
// stall: Autobahn with allow_empty_blocks off (its default). Tendermint and
// Autobahn with empty blocks enabled commit continuously.
func (n *NetworkConsensusSpec) CommitsOnDemand() bool {
	if !n.IsAutobahn() {
		return false
	}
	return n.Autobahn == nil || n.Autobahn.AllowEmptyBlocks == nil || !*n.Autobahn.AllowEmptyBlocks
}

// EffectiveEngine returns the engine a nil or empty spec resolves to.
func (c *ConsensusSpec) EffectiveEngine() ConsensusEngine {
	if c == nil || c.Engine == "" {
		return ConsensusEngineTendermint
	}
	return c.Engine
}

// IsAutobahn reports whether the effective engine is Autobahn.
func (c *ConsensusSpec) IsAutobahn() bool {
	return c.EffectiveEngine() == ConsensusEngineAutobahn
}

// IsEvmOnly reports the effective evmOnly value; false for a nil spec.
func (c *ConsensusSpec) IsEvmOnly() bool {
	return c != nil && c.EvmOnly
}
