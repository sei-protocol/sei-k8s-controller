package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/cosmos/btcutil/bech32"
	seiconfig "github.com/sei-protocol/sei-config"

	"github.com/sei-protocol/sei-k8s-controller/sidecarapi/wire"
)

const seiBech32HRP = "sei"

// btcutil's bech32 decode validates checksum + alphabet; cheaper than
// pulling sei-cosmos's sdk.AccAddressFromBech32 just for client-side
// validation. Sidecar still does the SDK-shape check server-side.
func validateSeiAccountAddress(addr string) error {
	hrp, _, err := bech32.Decode(addr, 1023) // bech32 spec max length
	if err != nil {
		return fmt.Errorf("address %q: %w", addr, err)
	}
	if hrp != seiBech32HRP {
		return fmt.Errorf("address %q: hrp %q, expected %q", addr, hrp, seiBech32HRP)
	}
	return nil
}

// TaskBuilder is implemented by every typed task struct. It converts a
// strongly-typed task description into the generic TaskRequest wire format
// and validates required fields before submission.
type TaskBuilder interface {
	TaskType() string
	Validate() error
	ToTaskRequest() TaskRequest
}

// Task type constants re-exported from wire for external consumers.
const (
	TaskTypeSnapshotRestore    = string(wire.TaskSnapshotRestore)
	TaskTypeConfigPatch        = string(wire.TaskConfigPatch)
	TaskTypeConfigApply        = string(wire.TaskConfigApply)
	TaskTypeConfigValidate     = string(wire.TaskConfigValidate)
	TaskTypeMarkReady          = string(wire.TaskMarkReady)
	TaskTypeRestartSeid        = string(wire.TaskRestartSeid)
	TaskTypeConfigureGenesis   = string(wire.TaskConfigureGenesis)
	TaskTypeConfigureStateSync = string(wire.TaskConfigureStateSync)
	TaskTypeSnapshotUpload     = string(wire.TaskSnapshotUpload)
	TaskTypeSnapshotUploadOnce = string(wire.TaskSnapshotUploadOnce)
	TaskTypeAwaitCondition     = string(wire.TaskAwaitCondition)

	TaskTypeGenerateIdentity       = string(wire.TaskGenerateIdentity)
	TaskTypeGenerateGentx          = string(wire.TaskGenerateGentx)
	TaskTypeUploadGenesisArtifacts = string(wire.TaskUploadGenesisArtifacts)
	TaskTypeAssembleGenesis        = string(wire.TaskAssembleAndUploadGenesis)
	TaskTypeSetGenesisPeers        = string(wire.TaskSetGenesisPeers)

	TaskTypeGovVote                    = string(wire.TaskGovVote)
	TaskTypeGovSoftwareUpgrade         = string(wire.TaskGovSoftwareUpgrade)
	TaskTypeGovParamChange             = string(wire.TaskGovParamChange)
	TaskTypeGovUpdateInstantiateConfig = string(wire.TaskGovUpdateInstantiateConfig)

	TaskTypeMarkNotReady = string(wire.TaskMarkNotReady)
	TaskTypeStopSeid     = string(wire.TaskStopSeid)
	TaskTypeResetData    = string(wire.TaskResetData)

	TaskTypeAwaitSeidStart         = string(wire.TaskAwaitSeidStart)
	TaskTypeResetDataKeepSignState = string(wire.TaskResetDataKeepSignState)
	TaskTypeEVMDigest              = string(wire.TaskEVMDigest)
	TaskTypeUnjail                 = string(wire.TaskUnjail)
)

// Snapshot-upload outcome contract, re-exported from wire so CLI consumers
// classify a result against the same definition the handler emits.
type (
	UploadOutcome = wire.UploadOutcome
	NoopReason    = wire.NoopReason
)

const (
	OutcomeUploaded = wire.OutcomeUploaded
	OutcomeNoop     = wire.OutcomeNoop
	OutcomeError    = wire.OutcomeError

	NoopFewerThanTwoSnapshots = wire.NoopFewerThanTwoSnapshots
	NoopNoCompletedSnapshots  = wire.NoopNoCompletedSnapshots
	NoopAlreadyUploaded       = wire.NoopAlreadyUploaded
)

// Known condition and action values for AwaitConditionTask.
const (
	ConditionHeight     = "height"
	ConditionCatchingUp = "catchingUp"
	ActionSIGTERM       = "SIGTERM_SEID"
)

// SnapshotRestoreTask downloads and extracts a snapshot archive from S3.
// S3 coordinates are derived by the sidecar from its environment.
// TargetHeight selects the highest available snapshot <= that height.
// When zero, the latest snapshot (from latest.txt) is used.
type SnapshotRestoreTask struct {
	TargetHeight int64
}

func (t SnapshotRestoreTask) TaskType() string { return TaskTypeSnapshotRestore }

func (t SnapshotRestoreTask) Validate() error { return nil }

func (t SnapshotRestoreTask) ToTaskRequest() TaskRequest {
	var p *map[string]any
	if t.TargetHeight > 0 {
		m := map[string]any{"targetHeight": t.TargetHeight}
		p = &m
	}
	req := TaskRequest{Type: t.TaskType(), Params: p}
	return req
}

// SnapshotUploadTask archives and streams a local snapshot to S3.
// S3 coordinates are derived by the sidecar from its environment.
type SnapshotUploadTask struct {
}

func (t SnapshotUploadTask) TaskType() string { return TaskTypeSnapshotUpload }

func (t SnapshotUploadTask) Validate() error { return nil }

func (t SnapshotUploadTask) ToTaskRequest() TaskRequest {
	req := TaskRequest{Type: t.TaskType()}
	return req
}

// SnapshotUploadOnceTask runs a single snapshot upload and reaches a real
// terminal (completed with an outcome, or failed) rather than looping. A poller
// reads the structured result to distinguish uploaded / noop / error. S3
// coordinates and the per-task deadline are derived by the sidecar from its
// environment.
//
// Each invocation MUST be submitted with a fresh, unique task ID. The engine
// coalesces a resubmit onto an existing Completed row without re-running, so a
// reused ID reads back the prior run's stale result and never uploads.
type SnapshotUploadOnceTask struct{}

func (t SnapshotUploadOnceTask) TaskType() string { return TaskTypeSnapshotUploadOnce }

func (t SnapshotUploadOnceTask) Validate() error { return nil }

func (t SnapshotUploadOnceTask) ToTaskRequest() TaskRequest {
	return TaskRequest{Type: t.TaskType()}
}

// ConfigureGenesisTask instructs the sidecar to resolve and write genesis.json.
// The sidecar resolves genesis from its chain ID: embedded config is checked
// first, then S3 fallback at {bucket}/{chainID}/genesis.json using env vars.
//
// ExpectedGenesisHash is the bare SHA-256 hex digest (no "sha256:" prefix) the
// downloaded genesis.json must match. When set it gates the S3 download and the
// sidecar fails closed on mismatch. When empty the download is unverified —
// callers that omit it (and the field is omitted from the wire request) keep
// the sidecar's pre-verification behavior.
//
// Autobahn also fetches {bucket}/{chainID}/autobahn.json into config/. The
// ceremony uploads that artifact before genesis.json, so the sidecar treats
// its absence after genesis.json landed as terminal.
type ConfigureGenesisTask struct {
	ExpectedGenesisHash string
	Autobahn            bool
}

func (t ConfigureGenesisTask) TaskType() string { return TaskTypeConfigureGenesis }

func (t ConfigureGenesisTask) Validate() error { return nil }

func (t ConfigureGenesisTask) ToTaskRequest() TaskRequest {
	p := map[string]any{}
	if t.ExpectedGenesisHash != "" {
		p["expectedGenesisHash"] = t.ExpectedGenesisHash
	}
	if t.Autobahn {
		p["autobahn"] = true
	}
	if len(p) == 0 {
		return TaskRequest{Type: t.TaskType()}
	}
	return TaskRequest{Type: t.TaskType(), Params: &p}
}

// ConfigPatchTask applies generic TOML merge-patches to seid config files.
// Files maps a filename (e.g. "config.toml", "app.toml") to a nested patch
// that will be recursively merged into the existing file.
type ConfigPatchTask struct {
	Files map[string]map[string]any
}

func (t ConfigPatchTask) TaskType() string { return TaskTypeConfigPatch }

func (t ConfigPatchTask) Validate() error {
	if len(t.Files) == 0 {
		return fmt.Errorf("config-patch: at least one file is required")
	}
	return nil
}

func (t ConfigPatchTask) ToTaskRequest() TaskRequest {
	files := make(map[string]any, len(t.Files))
	for k, v := range t.Files {
		files[k] = v
	}
	p := map[string]any{"files": files}
	req := TaskRequest{Type: t.TaskType(), Params: &p}
	return req
}

// ConfigureStateSyncTask discovers a trust point and configures state sync.
// When UseLocalSnapshot is true, the task uses the locally-restored snapshot
// height as the trust height and sets use-local-snapshot = true in config.toml.
type ConfigureStateSyncTask struct {
	UseLocalSnapshot bool
	TrustPeriod      string
	BackfillBlocks   int64
	RpcServers       []string
}

func (t ConfigureStateSyncTask) TaskType() string { return TaskTypeConfigureStateSync }
func (t ConfigureStateSyncTask) Validate() error  { return nil }

func (t ConfigureStateSyncTask) ToTaskRequest() TaskRequest {
	p := map[string]any{}
	if t.UseLocalSnapshot {
		p["useLocalSnapshot"] = true
	}
	if t.TrustPeriod != "" {
		p["trustPeriod"] = t.TrustPeriod
	}
	if t.BackfillBlocks > 0 {
		p["backfillBlocks"] = t.BackfillBlocks
	}
	if len(t.RpcServers) > 0 {
		p["rpcServers"] = t.RpcServers
	}
	var req TaskRequest
	if len(p) == 0 {
		req = TaskRequest{Type: t.TaskType()}
	} else {
		req = TaskRequest{Type: t.TaskType(), Params: &p}
	}
	return req
}

// MarkReadyTask signals that bootstrap is complete.
type MarkReadyTask struct{}

func (t MarkReadyTask) TaskType() string { return TaskTypeMarkReady }
func (t MarkReadyTask) Validate() error  { return nil }

func (t MarkReadyTask) ToTaskRequest() TaskRequest {
	req := TaskRequest{Type: t.TaskType()}
	return req
}

// RestartSeidTask restarts the co-located seid process in place so it
// re-reads config.toml without bouncing the sidecar. The task completes
// once UpCheck answers again; a nil UpCheck means HTTP GET /status on the
// local CometBFT RPC port, which a seed never serves.
type RestartSeidTask struct {
	UpCheck *wire.UpCheck
}

func (t RestartSeidTask) TaskType() string { return TaskTypeRestartSeid }

func (t RestartSeidTask) Validate() error {
	if t.UpCheck == nil {
		return nil
	}
	if err := t.UpCheck.Validate(); err != nil {
		return fmt.Errorf("restart-seid: %w", err)
	}
	return nil
}

func (t RestartSeidTask) ToTaskRequest() TaskRequest {
	return upCheckTaskRequest(t.TaskType(), t.UpCheck)
}

func upCheckTaskRequest(taskType string, check *wire.UpCheck) TaskRequest {
	req := TaskRequest{Type: taskType}
	if check != nil {
		p := map[string]any{"upCheck": map[string]any{
			"scheme": string(check.Scheme),
			"port":   check.Port,
			"path":   check.Path,
		}}
		req.Params = &p
	}
	return req
}

// MarkNotReadyTask re-arms the seid start gate for a node hold: it purges
// recorded mark-ready results and flips the sidecar readiness flag false, so
// the next container restart parks seid at the gate (healthz 503).
//
// Consumers MUST poll this task to a terminal state (never fire-and-forget):
// the purge it performs is a precondition for the destructive steps that follow
// in the hold recipe, so releasing the next step before it completes is unsafe.
// This contrasts with mark-ready, which is fire-and-forget by design.
type MarkNotReadyTask struct{}

func (t MarkNotReadyTask) TaskType() string { return TaskTypeMarkNotReady }
func (t MarkNotReadyTask) Validate() error  { return nil }

func (t MarkNotReadyTask) ToTaskRequest() TaskRequest {
	return TaskRequest{Type: t.TaskType()}
}

// StopSeidTask SIGTERMs the co-located seid process and confirms it exited,
// without waiting for it to come back up. Paired with a prior mark-not-ready,
// the restarted container blocks at the gate instead of booting. UpCheck is
// the honesty check that refuses to report a stop while seid still answers;
// nil means HTTP GET /status on the local CometBFT RPC port.
type StopSeidTask struct {
	UpCheck *wire.UpCheck
}

func (t StopSeidTask) TaskType() string { return TaskTypeStopSeid }

func (t StopSeidTask) Validate() error {
	if t.UpCheck == nil {
		return nil
	}
	if err := t.UpCheck.Validate(); err != nil {
		return fmt.Errorf("stop-seid: %w", err)
	}
	return nil
}

func (t StopSeidTask) ToTaskRequest() TaskRequest {
	return upCheckTaskRequest(t.TaskType(), t.UpCheck)
}

// AwaitSeidStartTask completes once a `seid start` process runs in the pod. It
// reads /proc and changes nothing. Consumers poll it to a terminal state.
type AwaitSeidStartTask struct{}

func (t AwaitSeidStartTask) TaskType() string { return TaskTypeAwaitSeidStart }
func (t AwaitSeidStartTask) Validate() error  { return nil }

func (t AwaitSeidStartTask) ToTaskRequest() TaskRequest {
	return TaskRequest{Type: t.TaskType()}
}

// ResetDataKeepSignStateTask is ResetDataTask under the type name that only a
// sidecar which keeps the sign state accepts. Use it wherever a validator's
// data may be reset: an older sidecar fails the submission instead of running
// a reset that zeroes priv_validator_state.json.
type ResetDataKeepSignStateTask struct{}

func (t ResetDataKeepSignStateTask) TaskType() string { return TaskTypeResetDataKeepSignState }
func (t ResetDataKeepSignStateTask) Validate() error  { return nil }

func (t ResetDataKeepSignStateTask) ToTaskRequest() TaskRequest {
	return TaskRequest{Type: t.TaskType()}
}

// ResetDataTask clears the chain data directory (data/ only) and removes the
// state-sync completion marker so the node re-bootstraps. It keeps an existing
// priv_validator_state.json and writes a zero one only when none exists. It
// refuses while seid's RPC serves, while a seid or seidb process runs in the
// pod, and when config.toml moves [priv-validator] state-file.
type ResetDataTask struct{}

func (t ResetDataTask) TaskType() string { return TaskTypeResetData }
func (t ResetDataTask) Validate() error  { return nil }

func (t ResetDataTask) ToTaskRequest() TaskRequest {
	return TaskRequest{Type: t.TaskType()}
}

// SetGenesisPeersTask requests the sidecar to publish this node's peer
// entry to the shared genesis peers list (S3 coordinates derived from
// the sidecar environment).
type SetGenesisPeersTask struct{}

func (t SetGenesisPeersTask) TaskType() string { return TaskTypeSetGenesisPeers }
func (t SetGenesisPeersTask) Validate() error  { return nil }

func (t SetGenesisPeersTask) ToTaskRequest() TaskRequest {
	req := TaskRequest{Type: t.TaskType()}
	return req
}

// ConfigApplyTask generates or patches node config using sei-config's
// intent resolution pipeline. The caller builds a ConfigIntent describing
// the desired state; the sidecar resolves it via sei-config.
type ConfigApplyTask struct {
	Intent seiconfig.ConfigIntent
}

func (t ConfigApplyTask) TaskType() string { return TaskTypeConfigApply }

func (t ConfigApplyTask) Validate() error {
	result := seiconfig.ValidateIntent(t.Intent)
	if !result.Valid {
		return fmt.Errorf("config-apply: invalid intent: %v", result.Diagnostics)
	}
	return nil
}

func (t ConfigApplyTask) ToTaskRequest() TaskRequest {
	p := map[string]any{
		"mode":          string(t.Intent.Mode),
		"incremental":   t.Intent.Incremental,
		"targetVersion": t.Intent.TargetVersion,
	}
	if len(t.Intent.Overrides) > 0 {
		overrides := make(map[string]any, len(t.Intent.Overrides))
		for k, v := range t.Intent.Overrides {
			overrides[k] = v
		}
		p["overrides"] = overrides
	}
	req := TaskRequest{Type: t.TaskType(), Params: &p}
	return req
}

// ConfigValidateTask reads on-disk config and returns validation diagnostics.
type ConfigValidateTask struct{}

func (t ConfigValidateTask) TaskType() string { return TaskTypeConfigValidate }
func (t ConfigValidateTask) Validate() error  { return nil }

func (t ConfigValidateTask) ToTaskRequest() TaskRequest {
	req := TaskRequest{Type: t.TaskType()}
	return req
}

// GenerateIdentityTask creates validator identity (keys, node ID).
type GenerateIdentityTask struct {
	ChainID string
	Moniker string
}

func (t GenerateIdentityTask) TaskType() string { return TaskTypeGenerateIdentity }

func (t GenerateIdentityTask) Validate() error {
	if t.ChainID == "" {
		return fmt.Errorf("generate-identity: missing required field ChainID")
	}
	if t.Moniker == "" {
		return fmt.Errorf("generate-identity: missing required field Moniker")
	}
	return nil
}

func (t GenerateIdentityTask) ToTaskRequest() TaskRequest {
	p := map[string]any{
		"chainId": t.ChainID,
		"moniker": t.Moniker,
	}
	req := TaskRequest{Type: t.TaskType(), Params: &p}
	return req
}

// GenerateGentxTask creates a gentx for the validator. The handler discovers
// the node's own account address from the keys generated during identity
// creation and funds it with AccountBalance before generating the gentx.
type GenerateGentxTask struct {
	ChainID        string
	StakingAmount  string
	AccountBalance string
}

func (t GenerateGentxTask) TaskType() string { return TaskTypeGenerateGentx }

func (t GenerateGentxTask) Validate() error {
	if t.ChainID == "" {
		return fmt.Errorf("generate-gentx: missing required field ChainID")
	}
	if t.StakingAmount == "" {
		return fmt.Errorf("generate-gentx: missing required field StakingAmount")
	}
	if t.AccountBalance == "" {
		return fmt.Errorf("generate-gentx: missing required field AccountBalance")
	}
	return nil
}

func (t GenerateGentxTask) ToTaskRequest() TaskRequest {
	p := map[string]any{
		"chainId":        t.ChainID,
		"stakingAmount":  t.StakingAmount,
		"accountBalance": t.AccountBalance,
	}
	req := TaskRequest{Type: t.TaskType(), Params: &p}
	return req
}

// UploadGenesisArtifactsTask uploads identity.json and gentx.json to S3.
// S3 coordinates are derived by the sidecar from its environment.
//
// Autobahn widens identity.json with the validator's Autobahn public inputs
// (validator and node public keys, advertised P2P address, EVM-RPC URL) for
// the assembler's gen-autobahn-config step; Namespace is then required.
type UploadGenesisArtifactsTask struct {
	NodeName  string
	Namespace string
	Autobahn  bool
}

func (t UploadGenesisArtifactsTask) TaskType() string { return TaskTypeUploadGenesisArtifacts }

func (t UploadGenesisArtifactsTask) Validate() error {
	if t.NodeName == "" {
		return fmt.Errorf("upload-genesis-artifacts: missing required field NodeName")
	}
	if t.Autobahn && t.Namespace == "" {
		return fmt.Errorf("upload-genesis-artifacts: Namespace is required when Autobahn is set")
	}
	return nil
}

func (t UploadGenesisArtifactsTask) ToTaskRequest() TaskRequest {
	p := map[string]any{
		"nodeName": t.NodeName,
	}
	if t.Autobahn {
		p["namespace"] = t.Namespace
		p["autobahn"] = true
	}
	req := TaskRequest{Type: t.TaskType(), Params: &p}
	return req
}

// GenesisNodeParam is the wire format for nodes[] in assemble-and-upload-genesis.
type GenesisNodeParam struct {
	Name string `json:"name"`
}

// GenesisAccountEntry and GenesisAccountVesting are the wire contract, aliased
// here so callers keep writing client.GenesisAccountEntry. The sidecar's
// handler side (sidecar/tasks) aliases the same definitions, so the request
// this package builds and the payload the server unmarshals cannot drift.
type (
	GenesisAccountEntry   = wire.GenesisAccountEntry
	GenesisAccountVesting = wire.GenesisAccountVesting
)

func genesisAccountsToWire(accounts []GenesisAccountEntry) []any {
	if len(accounts) == 0 {
		return nil
	}
	out := make([]any, len(accounts))
	for i, a := range accounts {
		entry := map[string]any{"address": a.Address, "balance": a.Balance}
		if a.Vesting != nil {
			entry["vesting"] = map[string]any{
				"amount":  a.Vesting.Amount,
				"endTime": a.Vesting.EndTime,
				"delayed": a.Vesting.Delayed,
			}
		}
		out[i] = entry
	}
	return out
}

// Balance shape is validated server-side via sdk.ParseCoinsNormalized.
func validateGenesisAccounts(prefix string, accounts []GenesisAccountEntry) error {
	for i, a := range accounts {
		if a.Address == "" {
			return fmt.Errorf("%s: accounts[%d] missing required field Address", prefix, i)
		}
		if a.Balance == "" {
			return fmt.Errorf("%s: accounts[%d] missing required field Balance", prefix, i)
		}
		if err := validateSeiAccountAddress(a.Address); err != nil {
			return fmt.Errorf("%s: accounts[%d]: %w", prefix, i, err)
		}
		if a.Vesting != nil {
			if a.Vesting.Amount == "" {
				return fmt.Errorf("%s: accounts[%d].vesting missing required field Amount", prefix, i)
			}
			if a.Vesting.EndTime <= 0 {
				return fmt.Errorf("%s: accounts[%d].vesting: EndTime must be a positive unix timestamp", prefix, i)
			}
		}
	}
	return nil
}

// AssembleAndUploadGenesisTask collects per-node artifacts and produces final genesis.json.
// S3 coordinates are derived by the sidecar from its environment.
//
// Overrides is a flat map of dotted-path keys into genesis.app_state to raw
// JSON values, applied to the assembled genesis after collect-gentxs runs.
// The controller validates keys (immutability post-bootstrap) via CEL; the
// sidecar applies them verbatim and fails loudly on bad paths.
//
// RESULT: this task produces the assembled genesis.json's bare SHA-256 hex
// digest (the value the controller writes to status.genesisHash and plumbs
// into followers' ConfigureGenesisTask.ExpectedGenesisHash). The digest is
// returned in-band on the task result as {"genesisHash":"<bare-hex>"}, which
// the controller reads over the trusted GET /v0/tasks/{id} channel. It is
// never written to S3, where the prefix is attacker-writable.
//
// ConsensusParams is one JSON object shaped like genesis.consensus_params,
// deep-merged over the assembled genesis. Autobahn makes the assembler
// generate autobahn.json from every validator's identity.json and upload it
// before genesis.json; AutobahnConfig sets that file's values, and Autobahn
// requires it.
type AssembleAndUploadGenesisTask struct {
	AccountBalance  string
	Namespace       string
	Nodes           []GenesisNodeParam
	Accounts        []GenesisAccountEntry
	Overrides       map[string]json.RawMessage
	ConsensusParams json.RawMessage
	Autobahn        bool
	AutobahnConfig  *AutobahnConfigParams
}

// AutobahnMaxTxsPerBlockCeiling is sei-tendermint's autobahn/types.MaxTxsPerBlock,
// the value the producer clamps max_txs_per_block to and gen-autobahn-config's default.
const AutobahnMaxTxsPerBlockCeiling = 2_000

// AutobahnConfigParams sets the ceremony's autobahn.json values, and with
// EpochLength genesis.json's autobahn.epoch_length. EvmChainID is evm_chain_id
// and is required. The other fields override gen-autobahn-config's or seid's
// defaults, and a nil pointer, zero or empty string keeps the default.
// BlockInterval is a Go duration string. A nil EnableEvmProxy leaves
// enable_evm_proxy out of the artifact entirely, so seid's own default (true)
// applies.
type AutobahnConfigParams struct {
	EvmChainID uint64 `json:"evmChainId"`

	BlockInterval    string `json:"blockInterval,omitempty"`
	AllowEmptyBlocks *bool  `json:"allowEmptyBlocks,omitempty"`
	MaxTxsPerBlock   *int64 `json:"maxTxsPerBlock,omitempty"`
	EnableEvmProxy   *bool  `json:"enableEvmProxy,omitempty"`

	EvmGovernance *AutobahnEvmGovernanceParams `json:"evmGovernance,omitempty"`
	EvmStaking    *AutobahnEvmStakingParams    `json:"evmStaking,omitempty"`
	EvmAlloc      *AutobahnEvmAllocParams      `json:"evmAlloc,omitempty"`
	EpochLength   uint64                       `json:"epochLength,omitempty"`
}

// AutobahnEvmStakingParams enables autobahn.json evm_staking, with an
// evm_stake for every validator in which its operator key self-delegates
// SelfDelegationSei whole SEI from its evm_alloc balance. It requires
// EvmGovernance and an EvmAlloc.OperatorBalanceSei of at least
// SelfDelegationSei. Each other field replaces one staking default; a nil or
// empty one keeps it. A sidecar that predates this field ignores it and writes
// no evm_staking, so the sidecar image must be rolled before a controller that
// sends it.
type AutobahnEvmStakingParams struct {
	SelfDelegationSei      uint64  `json:"selfDelegationSei"`
	UnbondingTime          string  `json:"unbondingTime,omitempty"`
	MaxValidators          *uint32 `json:"maxValidators,omitempty"`
	MaxEntries             *uint32 `json:"maxEntries,omitempty"`
	CreateValidatorEnabled *bool   `json:"createValidatorEnabled,omitempty"`
}

// AutobahnEvmAllocParams is autobahn.json evm_alloc: OperatorBalanceSei whole
// SEI for each validator's operator key, plus each of Accounts. It must fund
// at least one account. A sidecar that predates this field ignores it and
// writes no evm_alloc.
type AutobahnEvmAllocParams struct {
	OperatorBalanceSei uint64                    `json:"operatorBalanceSei,omitempty"`
	Accounts           []AutobahnEvmAccountParam `json:"accounts,omitempty"`
}

// AutobahnEvmAccountParam is one evm_alloc account: a 0x-prefixed EVM address
// and its balance in whole SEI.
type AutobahnEvmAccountParam struct {
	Address    string `json:"address"`
	BalanceSei uint64 `json:"balanceSei"`
}

// Bounds the staking precompile puts on AutobahnEvmStakingParams.
const (
	AutobahnMinUnbondingTime    = time.Second
	AutobahnMaxUnbondingTime    = time.Duration(1 << 62)
	AutobahnMaxBondedValidators = 100
)

// evmAddressPattern matches a 0x-prefixed 20-byte hex EVM address.
var evmAddressPattern = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)

// AutobahnEvmGovernanceParams enables autobahn.json evm_governance with
// x/gov's default params, VotingPeriod as the voting and deposit period and
// half of it as the expedited one. The assembler names each validator's
// operator-key EVM address as its evm_voter. A sidecar that predates this
// field ignores it and writes no evm_governance, so the sidecar image must be
// rolled before a controller that sends it.
//
// AppliedUpgrades is evm_governance.applied_upgrades, the upgrade names the
// chain starts past; gen-autobahn-config writes the binary's release list.
type AutobahnEvmGovernanceParams struct {
	VotingPeriod       string   `json:"votingPeriod"`
	StartingProposalID uint64   `json:"startingProposalId,omitempty"`
	AppliedUpgrades    []string `json:"appliedUpgrades,omitempty"`
}

// Bounds on AutobahnEvmGovernanceParams.VotingPeriod: gen-autobahn-config's
// floor and the gov precompile's MaxVotingPeriod.
const (
	AutobahnMinGovVotingPeriod = 2 * time.Second
	AutobahnMaxGovVotingPeriod = 30 * 24 * time.Hour
	// AutobahnMaxUpgradeNameLength is the upgrade precompile's MaxNameLength.
	AutobahnMaxUpgradeNameLength = 128
)

func (a *AutobahnConfigParams) validate() error {
	if a == nil {
		return nil
	}
	if a.BlockInterval != "" {
		d, err := time.ParseDuration(a.BlockInterval)
		if err != nil {
			return fmt.Errorf("AutobahnConfig.BlockInterval %q: %w", a.BlockInterval, err)
		}
		if d <= 0 {
			return fmt.Errorf("AutobahnConfig.BlockInterval %q must be positive", a.BlockInterval)
		}
	}
	if a.MaxTxsPerBlock != nil && (*a.MaxTxsPerBlock < 1 || *a.MaxTxsPerBlock > AutobahnMaxTxsPerBlockCeiling) {
		return fmt.Errorf("AutobahnConfig.MaxTxsPerBlock %d must be in [1, %d]", *a.MaxTxsPerBlock, AutobahnMaxTxsPerBlockCeiling)
	}
	if g := a.EvmGovernance; g != nil {
		d, err := time.ParseDuration(g.VotingPeriod)
		if err != nil {
			return fmt.Errorf("AutobahnConfig.EvmGovernance.VotingPeriod %q: %w", g.VotingPeriod, err)
		}
		if d < AutobahnMinGovVotingPeriod || d > AutobahnMaxGovVotingPeriod {
			return fmt.Errorf("AutobahnConfig.EvmGovernance.VotingPeriod %q must be in [%s, %s]", g.VotingPeriod, AutobahnMinGovVotingPeriod, AutobahnMaxGovVotingPeriod)
		}
		seen := make(map[string]bool, len(g.AppliedUpgrades))
		for i, name := range g.AppliedUpgrades {
			switch {
			case name == "" || len(name) > AutobahnMaxUpgradeNameLength:
				return fmt.Errorf("AutobahnConfig.EvmGovernance.AppliedUpgrades[%d] %q must be 1 to %d bytes", i, name, AutobahnMaxUpgradeNameLength)
			case seen[name]:
				return fmt.Errorf("AutobahnConfig.EvmGovernance.AppliedUpgrades repeats %q", name)
			}
			seen[name] = true
		}
	}
	if s := a.EvmStaking; s != nil {
		if a.EvmGovernance == nil {
			return fmt.Errorf("AutobahnConfig.EvmStaking requires EvmGovernance")
		}
		if err := s.validate(); err != nil {
			return err
		}
		if a.EvmAlloc == nil || a.EvmAlloc.OperatorBalanceSei < s.SelfDelegationSei {
			return fmt.Errorf("AutobahnConfig.EvmStaking requires EvmAlloc.OperatorBalanceSei of at least SelfDelegationSei %d", s.SelfDelegationSei)
		}
	}
	return a.EvmAlloc.validate()
}

func (s *AutobahnEvmStakingParams) validate() error {
	if s.SelfDelegationSei == 0 {
		return fmt.Errorf("AutobahnConfig.EvmStaking.SelfDelegationSei must be at least 1")
	}
	if s.UnbondingTime != "" {
		d, err := time.ParseDuration(s.UnbondingTime)
		if err != nil {
			return fmt.Errorf("AutobahnConfig.EvmStaking.UnbondingTime %q: %w", s.UnbondingTime, err)
		}
		if d < AutobahnMinUnbondingTime || d > AutobahnMaxUnbondingTime {
			return fmt.Errorf("AutobahnConfig.EvmStaking.UnbondingTime %q must be in [%s, %s]", s.UnbondingTime, AutobahnMinUnbondingTime, AutobahnMaxUnbondingTime)
		}
	}
	if s.MaxValidators != nil && (*s.MaxValidators == 0 || *s.MaxValidators > AutobahnMaxBondedValidators) {
		return fmt.Errorf("AutobahnConfig.EvmStaking.MaxValidators %d must be in [1, %d]", *s.MaxValidators, AutobahnMaxBondedValidators)
	}
	if s.MaxEntries != nil && *s.MaxEntries == 0 {
		return fmt.Errorf("AutobahnConfig.EvmStaking.MaxEntries must be positive")
	}
	return nil
}

func (a *AutobahnEvmAllocParams) validate() error {
	if a == nil {
		return nil
	}
	if a.OperatorBalanceSei == 0 && len(a.Accounts) == 0 {
		return fmt.Errorf("AutobahnConfig.EvmAlloc funds no account")
	}
	seen := make(map[string]bool, len(a.Accounts))
	for i, account := range a.Accounts {
		if !evmAddressPattern.MatchString(account.Address) {
			return fmt.Errorf("AutobahnConfig.EvmAlloc.Accounts[%d].Address %q is not a 0x-prefixed EVM address", i, account.Address)
		}
		if account.BalanceSei == 0 {
			return fmt.Errorf("AutobahnConfig.EvmAlloc.Accounts[%d].BalanceSei must be at least 1", i)
		}
		key := strings.ToLower(account.Address)
		if seen[key] {
			return fmt.Errorf("AutobahnConfig.EvmAlloc.Accounts repeats %s", account.Address)
		}
		seen[key] = true
	}
	return nil
}

func (t AssembleAndUploadGenesisTask) TaskType() string { return TaskTypeAssembleGenesis }

func (t AssembleAndUploadGenesisTask) Validate() error {
	if t.AccountBalance == "" {
		return fmt.Errorf("assemble-and-upload-genesis: missing required field AccountBalance")
	}
	if t.Namespace == "" {
		return fmt.Errorf("assemble-and-upload-genesis: missing required field Namespace")
	}
	if len(t.Nodes) == 0 {
		return fmt.Errorf("assemble-and-upload-genesis: at least one node is required")
	}
	if len(t.ConsensusParams) > 0 {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(t.ConsensusParams, &obj); err != nil {
			return fmt.Errorf("assemble-and-upload-genesis: ConsensusParams must be a JSON object: %w", err)
		}
	}
	if t.AutobahnConfig != nil && !t.Autobahn {
		return fmt.Errorf("assemble-and-upload-genesis: AutobahnConfig requires Autobahn")
	}
	if t.Autobahn && (t.AutobahnConfig == nil || t.AutobahnConfig.EvmChainID == 0) {
		return fmt.Errorf("assemble-and-upload-genesis: Autobahn requires AutobahnConfig.EvmChainID")
	}
	if err := t.AutobahnConfig.validate(); err != nil {
		return fmt.Errorf("assemble-and-upload-genesis: %w", err)
	}
	return validateGenesisAccounts("assemble-and-upload-genesis", t.Accounts)
}

func (t AssembleAndUploadGenesisTask) ToTaskRequest() TaskRequest {
	nodes := make([]any, len(t.Nodes))
	for i, n := range t.Nodes {
		nodes[i] = map[string]any{"name": n.Name}
	}
	p := map[string]any{
		"accountBalance": t.AccountBalance,
		"namespace":      t.Namespace,
		"nodes":          nodes,
	}
	if accounts := genesisAccountsToWire(t.Accounts); accounts != nil {
		p["accounts"] = accounts
	}
	if len(t.Overrides) > 0 {
		overrides := make(map[string]any, len(t.Overrides))
		for k, v := range t.Overrides {
			overrides[k] = v
		}
		p["overrides"] = overrides
	}
	if len(t.ConsensusParams) > 0 {
		p["consensusParams"] = t.ConsensusParams
	}
	if t.Autobahn {
		p["autobahn"] = true
		if t.AutobahnConfig != nil {
			p["autobahnConfig"] = t.AutobahnConfig
		}
	}
	req := TaskRequest{Type: t.TaskType(), Params: &p}
	return req
}

// AwaitConditionTask blocks until a condition is met, then optionally
// executes a post-condition action. Currently supports the "height"
// condition and the "SIGTERM_SEID" action.
type AwaitConditionTask struct {
	Condition    string
	TargetHeight int64
	Action       string
}

func (t AwaitConditionTask) TaskType() string { return TaskTypeAwaitCondition }

func (t AwaitConditionTask) Validate() error {
	switch t.Condition {
	case ConditionHeight:
		if t.TargetHeight <= 0 {
			return fmt.Errorf("await-condition: height condition requires TargetHeight > 0")
		}
	case ConditionCatchingUp:
		// No parameters: caught-up is derived from the local node's /status
		// (catching_up=false, height>1).
	default:
		return fmt.Errorf("await-condition: unknown condition %q", t.Condition)
	}
	if t.Action != "" && t.Action != ActionSIGTERM {
		return fmt.Errorf("await-condition: unknown action %q", t.Action)
	}
	return nil
}

func (t AwaitConditionTask) ToTaskRequest() TaskRequest {
	p := map[string]any{
		"condition": t.Condition,
	}
	// targetHeight is meaningful only for the height condition; omit it
	// otherwise so a catchingUp request doesn't carry a spurious zero.
	if t.TargetHeight > 0 {
		p["targetHeight"] = t.TargetHeight
	}
	if t.Action != "" {
		p["action"] = t.Action
	}
	req := TaskRequest{Type: t.TaskType(), Params: &p}
	return req
}

// GovVoteTask submits a gov v1beta1 vote.
type GovVoteTask struct {
	ChainID    string
	KeyName    string
	ProposalID uint64
	Option     string // yes | no | abstain | no_with_veto
	Memo       string
	Fees       string
	Gas        uint64
}

func (t GovVoteTask) TaskType() string { return TaskTypeGovVote }

func (t GovVoteTask) Validate() error {
	if t.ChainID == "" {
		return errors.New("gov-vote: chainId required")
	}
	if t.KeyName == "" {
		return errors.New("gov-vote: keyName required")
	}
	if t.ProposalID == 0 {
		return errors.New("gov-vote: proposalId required (must be > 0)")
	}
	if _, err := wire.ParseVoteOption(t.Option); err != nil {
		return fmt.Errorf("gov-vote: %w", err)
	}
	if t.Fees == "" {
		return errors.New("gov-vote: fees required")
	}
	if t.Gas == 0 {
		return errors.New("gov-vote: gas required (must be > 0)")
	}
	return nil
}

func (t GovVoteTask) ToTaskRequest() TaskRequest {
	p := map[string]any{
		"chainId":    t.ChainID,
		"keyName":    t.KeyName,
		"proposalId": t.ProposalID,
		"option":     t.Option,
		"fees":       t.Fees,
		"gas":        t.Gas,
	}
	if t.Memo != "" {
		p["memo"] = t.Memo
	}
	return TaskRequest{Type: t.TaskType(), Params: &p}
}

// UnjailTask submits MsgUnjail for the validator whose operator account
// KeyName names. The sidecar refuses before broadcast when the account has no
// validator, the validator's self-delegation is missing or below its min
// self-delegation, or the validator is not jailed, still in its jail period,
// or tombstoned.
type UnjailTask struct {
	ChainID string
	KeyName string
	Memo    string
	Fees    string
	Gas     uint64
}

func (t UnjailTask) TaskType() string { return TaskTypeUnjail }

func (t UnjailTask) Validate() error {
	if t.ChainID == "" {
		return errors.New("unjail: chainId required")
	}
	if t.KeyName == "" {
		return errors.New("unjail: keyName required")
	}
	if t.Fees == "" {
		return errors.New("unjail: fees required")
	}
	if t.Gas == 0 {
		return errors.New("unjail: gas required (must be > 0)")
	}
	return nil
}

func (t UnjailTask) ToTaskRequest() TaskRequest {
	p := map[string]any{
		"chainId": t.ChainID,
		"keyName": t.KeyName,
		"fees":    t.Fees,
		"gas":     t.Gas,
	}
	if t.Memo != "" {
		p["memo"] = t.Memo
	}
	return TaskRequest{Type: t.TaskType(), Params: &p}
}

// GovSoftwareUpgradeTask submits a gov v1beta1 software-upgrade
// proposal. The chain auto-assigns proposalID; it is not returned via
// the task result (operators correlate via the memo's taskID= tag).
//
// REHYDRATION WARNING: MsgSubmitProposal is NOT chain-idempotent. See
// the handler doc in sidecar/tasks/gov_software_upgrade.go and #174.
type GovSoftwareUpgradeTask struct {
	ChainID string
	KeyName string

	Title       string
	Description string

	UpgradeName   string
	UpgradeHeight int64
	UpgradeInfo   string

	InitialDeposit string

	Memo string
	Fees string
	Gas  uint64
}

func (t GovSoftwareUpgradeTask) TaskType() string { return TaskTypeGovSoftwareUpgrade }

func (t GovSoftwareUpgradeTask) Validate() error {
	if t.ChainID == "" {
		return errors.New("gov-software-upgrade: chainId required")
	}
	if t.KeyName == "" {
		return errors.New("gov-software-upgrade: keyName required")
	}
	if t.Title == "" {
		return errors.New("gov-software-upgrade: title required")
	}
	if t.Description == "" {
		return errors.New("gov-software-upgrade: description required")
	}
	if t.UpgradeName == "" {
		return errors.New("gov-software-upgrade: upgradeName required")
	}
	if t.UpgradeHeight <= 0 {
		return errors.New("gov-software-upgrade: upgradeHeight required (must be > 0)")
	}
	if t.InitialDeposit == "" {
		return errors.New("gov-software-upgrade: initialDeposit required")
	}
	if t.Fees == "" {
		return errors.New("gov-software-upgrade: fees required")
	}
	if t.Gas == 0 {
		return errors.New("gov-software-upgrade: gas required (must be > 0)")
	}
	return nil
}

func (t GovSoftwareUpgradeTask) ToTaskRequest() TaskRequest {
	p := map[string]any{
		"chainId":        t.ChainID,
		"keyName":        t.KeyName,
		"title":          t.Title,
		"description":    t.Description,
		"upgradeName":    t.UpgradeName,
		"upgradeHeight":  t.UpgradeHeight,
		"initialDeposit": t.InitialDeposit,
		"fees":           t.Fees,
		"gas":            t.Gas,
	}
	if t.UpgradeInfo != "" {
		p["upgradeInfo"] = t.UpgradeInfo
	}
	if t.Memo != "" {
		p["memo"] = t.Memo
	}
	return TaskRequest{Type: t.TaskType(), Params: &p}
}

// ParamChangeInput is one (subspace, key, value) entry of a
// ParameterChangeProposal. Value is raw JSON of whatever shape the
// param's registered type expects — a scalar (100), a string
// ("86400000000000"), a bool, or an object. It is carried as
// json.RawMessage and stringified exactly ONCE in the handler
// (gov_param_change.go); a pre-escaped string would double-encode and
// fail at apply time. Integer-valued params must be JSON strings (e.g.
// "100"), not bare numbers — the sidecar decode is float64-based and
// loses precision above 2^53 (Sei large-integer params are string-encoded
// by convention).
type ParamChangeInput struct {
	Subspace string          `json:"subspace"`
	Key      string          `json:"key"`
	Value    json.RawMessage `json:"value"`
}

// GovParamChangeTask submits a gov v1beta1 ParameterChangeProposal. The
// chain auto-assigns proposalID; it is not returned via the task result
// (operators correlate via the memo's taskID= tag).
//
// REHYDRATION WARNING: MsgSubmitProposal is NOT chain-idempotent, and —
// unlike a software upgrade, which the upgrade module applies once at a
// named height — a param-change has no "applies once" safety net: a
// rehydration double-submit produces two real proposals and two
// deposits. See the handler doc in sidecar/tasks/gov_param_change.go
// and #174.
type GovParamChangeTask struct {
	ChainID string
	KeyName string

	Title       string
	Description string

	Changes []ParamChangeInput

	InitialDeposit string

	Memo string
	Fees string
	Gas  uint64
}

func (t GovParamChangeTask) TaskType() string { return TaskTypeGovParamChange }

func (t GovParamChangeTask) Validate() error {
	if t.ChainID == "" {
		return errors.New("gov-param-change: chainId required")
	}
	if t.KeyName == "" {
		return errors.New("gov-param-change: keyName required")
	}
	if t.Title == "" {
		return errors.New("gov-param-change: title required")
	}
	if t.Description == "" {
		return errors.New("gov-param-change: description required")
	}
	if len(t.Changes) == 0 {
		return errors.New("gov-param-change: at least one change required")
	}
	for i, c := range t.Changes {
		if c.Subspace == "" {
			return fmt.Errorf("gov-param-change: changes[%d].subspace required", i)
		}
		if c.Key == "" {
			return fmt.Errorf("gov-param-change: changes[%d].key required", i)
		}
		if len(c.Value) == 0 {
			return fmt.Errorf("gov-param-change: changes[%d].value required", i)
		}
	}
	if t.InitialDeposit == "" {
		return errors.New("gov-param-change: initialDeposit required")
	}
	if t.Fees == "" {
		return errors.New("gov-param-change: fees required")
	}
	if t.Gas == 0 {
		return errors.New("gov-param-change: gas required (must be > 0)")
	}
	return nil
}

func (t GovParamChangeTask) ToTaskRequest() TaskRequest {
	p := map[string]any{
		"chainId":        t.ChainID,
		"keyName":        t.KeyName,
		"title":          t.Title,
		"description":    t.Description,
		"changes":        t.Changes,
		"initialDeposit": t.InitialDeposit,
		"fees":           t.Fees,
		"gas":            t.Gas,
	}
	if t.Memo != "" {
		p["memo"] = t.Memo
	}
	return TaskRequest{Type: t.TaskType(), Params: &p}
}

// InstantiateConfigUpdateInput is one per-code update in a wasm
// UpdateInstantiateConfigProposal. Permission is "nobody", "everybody", or a
// sei bech32 account address (which maps to OnlyAddress).
type InstantiateConfigUpdateInput struct {
	CodeID     uint64 `json:"codeId"`
	Permission string `json:"permission"`
}

// GovUpdateInstantiateConfigTask submits a wasm
// UpdateInstantiateConfigProposal. The proposal rewrites the instantiate
// permission frozen into each referenced code's CodeInfo; changing the live
// wasm instantiate-default parameter does not update existing code.
//
// REHYDRATION WARNING: MsgSubmitProposal is NOT chain-idempotent. The sidecar's
// pre-broadcast TxMarker makes a same-task crash re-run adopt its in-flight tx,
// but deleting and recreating the owning SeiNodeTask mints a new task ID and
// therefore a duplicate proposal and deposit.
type GovUpdateInstantiateConfigTask struct {
	ChainID string
	KeyName string

	Title       string
	Description string

	Updates []InstantiateConfigUpdateInput

	InitialDeposit string

	Memo string
	Fees string
	Gas  uint64
}

func (t GovUpdateInstantiateConfigTask) TaskType() string {
	return TaskTypeGovUpdateInstantiateConfig
}

func (t GovUpdateInstantiateConfigTask) Validate() error {
	if t.ChainID == "" {
		return errors.New("gov-update-instantiate-config: chainId required")
	}
	if t.KeyName == "" {
		return errors.New("gov-update-instantiate-config: keyName required")
	}
	if t.Title == "" {
		return errors.New("gov-update-instantiate-config: title required")
	}
	if t.Description == "" {
		return errors.New("gov-update-instantiate-config: description required")
	}
	if len(t.Updates) == 0 {
		return errors.New("gov-update-instantiate-config: at least one update required")
	}
	seen := make(map[uint64]struct{}, len(t.Updates))
	for i, update := range t.Updates {
		if update.CodeID == 0 {
			return fmt.Errorf("gov-update-instantiate-config: updates[%d].codeId required (must be > 0)", i)
		}
		if _, ok := seen[update.CodeID]; ok {
			return fmt.Errorf("gov-update-instantiate-config: duplicate codeId %d", update.CodeID)
		}
		seen[update.CodeID] = struct{}{}
		switch update.Permission {
		case "nobody", "everybody":
		case "":
			return fmt.Errorf("gov-update-instantiate-config: updates[%d].permission required", i)
		default:
			if err := validateSeiAccountAddress(update.Permission); err != nil {
				return fmt.Errorf("gov-update-instantiate-config: updates[%d].permission: %w", i, err)
			}
		}
	}
	if t.InitialDeposit == "" {
		return errors.New("gov-update-instantiate-config: initialDeposit required")
	}
	if t.Fees == "" {
		return errors.New("gov-update-instantiate-config: fees required")
	}
	if t.Gas == 0 {
		return errors.New("gov-update-instantiate-config: gas required (must be > 0)")
	}
	return nil
}

func (t GovUpdateInstantiateConfigTask) ToTaskRequest() TaskRequest {
	p := map[string]any{
		"chainId":        t.ChainID,
		"keyName":        t.KeyName,
		"title":          t.Title,
		"description":    t.Description,
		"updates":        t.Updates,
		"initialDeposit": t.InitialDeposit,
		"fees":           t.Fees,
		"gas":            t.Gas,
	}
	if t.Memo != "" {
		p["memo"] = t.Memo
	}
	return TaskRequest{Type: t.TaskType(), Params: &p}
}

// EVM digest backends accepted by the evm-digest task, matching
// `seidb evm-logical-digest --backend`.
const (
	EVMDigestBackendMemiavl   = "memiavl"
	EVMDigestBackendComposite = "composite"
)

// EVMDigestTask runs `seidb evm-logical-digest` against the node's own store
// directories at Height and returns the report JSON object on the task result.
// Backend is memiavl for a reserve node and composite for a migrating one.
// OpenMode is the --memiavl-open-mode value; empty defaults server-side
// (currently "changelog").
type EVMDigestTask struct {
	Height   int64
	Backend  string
	OpenMode string
}

func (t EVMDigestTask) TaskType() string { return TaskTypeEVMDigest }

func (t EVMDigestTask) Validate() error {
	if t.Height <= 0 {
		return errors.New("evm-digest: height required (must be > 0)")
	}
	switch t.Backend {
	case EVMDigestBackendMemiavl, EVMDigestBackendComposite:
	default:
		return fmt.Errorf("evm-digest: backend must be %s or %s", EVMDigestBackendMemiavl, EVMDigestBackendComposite)
	}
	return nil
}

func (t EVMDigestTask) ToTaskRequest() TaskRequest {
	p := map[string]any{
		"height":  t.Height,
		"backend": t.Backend,
	}
	if t.OpenMode != "" {
		p["openMode"] = t.OpenMode
	}
	return TaskRequest{Type: t.TaskType(), Params: &p}
}
