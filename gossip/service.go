package gossip

import (
	crand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Fantom-foundation/lachesis-base/hash"
	"github.com/Fantom-foundation/lachesis-base/inter/dag"
	"github.com/Fantom-foundation/lachesis-base/inter/idx"
	"github.com/Fantom-foundation/lachesis-base/lachesis"
	"github.com/Fantom-foundation/lachesis-base/utils/workers"
	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/eth/protocols/snap"
	notify "github.com/ethereum/go-ethereum/event"
	"github.com/ethereum/go-ethereum/log"
	"github.com/ethereum/go-ethereum/node"
	"github.com/ethereum/go-ethereum/p2p"
	"github.com/ethereum/go-ethereum/p2p/dnsdisc"
	"github.com/ethereum/go-ethereum/p2p/enode"
	"github.com/ethereum/go-ethereum/p2p/enr"
	"github.com/ethereum/go-ethereum/rpc"

	"github.com/Fantom-foundation/go-opera/opera"

	"github.com/Fantom-foundation/go-opera/ethapi"
	"github.com/Fantom-foundation/go-opera/eventcheck"
	"github.com/Fantom-foundation/go-opera/eventcheck/basiccheck"
	"github.com/Fantom-foundation/go-opera/eventcheck/epochcheck"
	"github.com/Fantom-foundation/go-opera/eventcheck/gaspowercheck"
	"github.com/Fantom-foundation/go-opera/eventcheck/heavycheck"
	"github.com/Fantom-foundation/go-opera/eventcheck/parentscheck"
	"github.com/Fantom-foundation/go-opera/evmcore"
	"github.com/Fantom-foundation/go-opera/gossip/blockproc"
	"github.com/Fantom-foundation/go-opera/gossip/blockproc/drivermodule"
	"github.com/Fantom-foundation/go-opera/gossip/blockproc/eventmodule"
	"github.com/Fantom-foundation/go-opera/gossip/blockproc/evmmodule"
	"github.com/Fantom-foundation/go-opera/gossip/blockproc/sealmodule"
	"github.com/Fantom-foundation/go-opera/gossip/blockproc/verwatcher"
	"github.com/Fantom-foundation/go-opera/gossip/emitter"
	"github.com/Fantom-foundation/go-opera/gossip/filters"
	"github.com/Fantom-foundation/go-opera/gossip/gasprice"
	"github.com/Fantom-foundation/go-opera/gossip/proclogger"
	snapsync "github.com/Fantom-foundation/go-opera/gossip/protocols/snap"
	"github.com/Fantom-foundation/go-opera/inter"
	"github.com/Fantom-foundation/go-opera/logger"
	"github.com/Fantom-foundation/go-opera/opera/contracts/evmwriter"
	"github.com/Fantom-foundation/go-opera/payback"
	"github.com/Fantom-foundation/go-opera/utils/signers/gsignercache"
	"github.com/Fantom-foundation/go-opera/utils/wgmutex"
	"github.com/Fantom-foundation/go-opera/valkeystore"
	"github.com/Fantom-foundation/go-opera/vecmt"
)

type ServiceFeed struct {
	scope notify.SubscriptionScope

	newEpoch        notify.Feed
	newEmittedEvent notify.Feed
	newBlock        notify.Feed
	newLogs         notify.Feed
}

func (f *ServiceFeed) SubscribeNewEpoch(ch chan<- idx.Epoch) notify.Subscription {
	return f.scope.Track(f.newEpoch.Subscribe(ch))
}

func (f *ServiceFeed) SubscribeNewEmitted(ch chan<- *inter.EventPayload) notify.Subscription {
	return f.scope.Track(f.newEmittedEvent.Subscribe(ch))
}

func (f *ServiceFeed) SubscribeNewBlock(ch chan<- evmcore.ChainHeadNotify) notify.Subscription {
	return f.scope.Track(f.newBlock.Subscribe(ch))
}

func (f *ServiceFeed) SubscribeNewLogs(ch chan<- []*types.Log) notify.Subscription {
	return f.scope.Track(f.newLogs.Subscribe(ch))
}

type BlockProc struct {
	SealerModule     blockproc.SealerModule
	TxListenerModule blockproc.TxListenerModule
	PreTxTransactor  blockproc.TxTransactor
	PostTxTransactor blockproc.TxTransactor
	EventsModule     blockproc.ConfirmedEventsModule
	EVMModule        blockproc.EVM
}

func DefaultBlockProc() BlockProc {
	return BlockProc{
		SealerModule:     sealmodule.New(),
		TxListenerModule: drivermodule.NewDriverTxListenerModule(),
		PreTxTransactor:  drivermodule.NewDriverTxPreTransactor(),
		PostTxTransactor: drivermodule.NewDriverTxTransactor(),
		EventsModule:     eventmodule.New(),
		EVMModule:        evmmodule.New(),
	}
}

// Service implements go-ethereum/node.Service interface.
type Service struct {
	config Config

	// server
	p2pServer *p2p.Server
	Name      string

	accountManager *accounts.Manager

	// application
	store               *Store
	engine              lachesis.Consensus
	dagIndexer          *vecmt.Index
	engineMu            *sync.RWMutex
	emitters            []*emitter.Emitter
	txpool              TxPool
	heavyCheckReader    HeavyCheckReader
	gasPowerCheckReader GasPowerCheckReader
	checkers            *eventcheck.Checkers
	uniqueEventIDs      uniqueID

	// version watcher
	verWatcher *verwatcher.VerWarcher

	blockProcWg        sync.WaitGroup
	blockProcTasks     *workers.Workers
	blockProcTasksDone chan struct{}
	blockProcModules   BlockProc

	blockBusyFlag uint32
	eventBusyFlag uint32

	feed     ServiceFeed
	eventMux *notify.TypeMux //nolint:staticcheck // SA1019: TypeMux still used across service wiring; migrating to Feed is a behavioral change out of scope for lint cleanup

	gpo *gasprice.Oracle

	// application protocol
	handler *handler

	operaDialCandidates enode.Iterator
	snapDialCandidates  enode.Iterator

	EthAPI        *EthAPIBackend
	netRPCService *ethapi.PublicNetAPI

	procLogger *proclogger.Logger

	stopped   uint32
	haltCheck func(oldEpoch, newEpoch idx.Epoch, time time.Time) bool

	tflusher PeriodicFlusher

	paybackCache *payback.PaybackCache

	logger.Instance
}

func NewService(stack *node.Node, config Config, store *Store, blockProc BlockProc,
	engine lachesis.Consensus, dagIndexer *vecmt.Index, newTxPool func(evmcore.StateReader) TxPool,
	haltCheck func(oldEpoch, newEpoch idx.Epoch, age time.Time) bool) (*Service, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if err := checkUnprotectedTxsPolicy(config.AllowUnprotectedTxs, store.GetRules().NetworkID); err != nil {
		return nil, err
	}

	svc, err := newService(config, store, blockProc, engine, dagIndexer, newTxPool)
	if err != nil {
		return nil, err
	}

	svc.p2pServer = stack.Server()
	svc.accountManager = stack.AccountManager()
	svc.eventMux = stack.EventMux()
	svc.EthAPI.SetExtRPCEnabled(stack.Config().ExtRPCEnabled())
	// Create the net API service
	svc.netRPCService = ethapi.NewPublicNetAPI(svc.p2pServer, store.GetRules().NetworkID)
	svc.haltCheck = haltCheck

	// Initialize the EvmWriter's payback proxy address from current rules
	// so RPC calls (eth_call, eth_estimateGas) have the protection active
	// before the first block is processed.
	if pc, ok := opera.DefaultVMConfig.StatePrecompiles[evmwriter.ContractAddress].(*evmwriter.PreCompiledContract); ok {
		pc.SetPaybackProxyAddr(store.GetRules().Economy.QuotaCacheAddress)
		pc.SetElemont(store.GetRules().Upgrades.Elemont)
	}

	return svc, nil
}

// cryptoRandIntn returns a cryptographically random int in [0, n).
// On crypto/rand failure it terminates via log.Crit (which calls os.Exit(1)).
// This is intentional: crypto/rand failure indicates a broken OS entropy source,
// which is unrecoverable and unsafe for consensus-critical randomness.
func cryptoRandIntn(n int) int {
	if n <= 0 {
		return 0
	}
	var b [8]byte
	if _, err := crand.Read(b[:]); err != nil {
		log.Crit("crypto/rand unavailable", "err", err)
	}
	return int(binary.BigEndian.Uint64(b[:])>>1) % n
}

func stageHardcodedUpgrades(store *Store) bool {
	net := store.GetRules()
	hardcoded := opera.MainNetRulesForNetwork(net.NetworkID)
	if hardcoded == nil {
		return false
	}
	es := store.GetEpochState()
	bs := store.GetBlockState()
	pending := es.Rules.Copy()
	if bs.DirtyRules != nil {
		pending = bs.DirtyRules.Copy()
	}
	changed := false
	if pending.Upgrades.Cancun && !es.Rules.Upgrades.Shanghai {
		pending.Upgrades.Cancun = false
		changed = true
		log.Warn("Cleared prematurely staged Cancun upgrade; will restage after Shanghai is active")
	}
	if pending.Upgrades.Prague && !es.Rules.Upgrades.Cancun {
		pending.Upgrades.Prague = false
		changed = true
		log.Warn("Cleared prematurely staged Prague upgrade; will restage after Cancun is active")
	}
	if pending.Upgrades.VinuBLS12381 && !es.Rules.Upgrades.Prague {
		pending.Upgrades.VinuBLS12381 = false
		changed = true
		log.Warn("Cleared prematurely staged VinuBLS12381 upgrade; will restage after Prague is active")
	}
	if pending.Upgrades.VinuLatestEVM && !es.Rules.Upgrades.VinuBLS12381 {
		pending.Upgrades.VinuLatestEVM = false
		changed = true
		log.Warn("Cleared prematurely staged VinuLatestEVM upgrade; will restage after VinuBLS12381 is active")
	}
	if hardcoded.Upgrades.SfcV2 && !pending.Upgrades.SfcV2 {
		pending.Upgrades.SfcV2 = true
		changed = true
		log.Info("Staged SfcV2 upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.Podgorica && !pending.Upgrades.Podgorica {
		pending.Upgrades.Podgorica = true
		changed = true
		log.Info("Staged Podgorica upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.Elemont && !pending.Upgrades.Elemont {
		pending.Upgrades.Elemont = true
		changed = true
		log.Info("Staged Elemont upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.Shanghai && !pending.Upgrades.Shanghai {
		pending.Upgrades.Shanghai = true
		changed = true
		log.Info("Staged Shanghai upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.Cancun && !pending.Upgrades.Cancun {
		if es.Rules.Upgrades.Shanghai {
			pending.Upgrades.Cancun = true
			changed = true
			log.Info("Staged Cancun upgrade from binary rules; will activate at next epoch seal")
		} else {
			log.Info("Deferring Cancun upgrade from binary rules until Shanghai is active")
		}
	}
	if hardcoded.Upgrades.Prague && !pending.Upgrades.Prague {
		if es.Rules.Upgrades.Cancun {
			pending.Upgrades.Prague = true
			changed = true
			log.Info("Staged Prague upgrade from binary rules; will activate at next epoch seal")
		} else {
			log.Info("Deferring Prague upgrade from binary rules until Cancun is active")
		}
	}
	if hardcoded.Upgrades.VinuBLS12381 && !pending.Upgrades.VinuBLS12381 {
		if es.Rules.Upgrades.Prague {
			pending.Upgrades.VinuBLS12381 = true
			changed = true
			log.Info("Staged VinuBLS12381 upgrade from binary rules; will activate at next epoch seal")
		} else {
			log.Info("Deferring VinuBLS12381 upgrade from binary rules until Prague is active")
		}
	}
	if hardcoded.Upgrades.VinuLatestEVM && !pending.Upgrades.VinuLatestEVM {
		if es.Rules.Upgrades.VinuBLS12381 {
			pending.Upgrades.VinuLatestEVM = true
			changed = true
			log.Info("Staged VinuLatestEVM upgrade from binary rules; will activate at next epoch seal")
		} else {
			log.Info("Deferring VinuLatestEVM upgrade from binary rules until VinuBLS12381 is active")
		}
	}
	if hardcoded.Upgrades.SfcV2Patch && !pending.Upgrades.SfcV2Patch {
		pending.Upgrades.SfcV2Patch = true
		changed = true
		log.Info("Staged SfcV2Patch upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.SfcV2Patch2 && !pending.Upgrades.SfcV2Patch2 {
		pending.Upgrades.SfcV2Patch2 = true
		changed = true
		log.Info("Staged SfcV2Patch2 upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.SfcV2Patch3 && !pending.Upgrades.SfcV2Patch3 {
		pending.Upgrades.SfcV2Patch3 = true
		changed = true
		log.Info("Staged SfcV2Patch3 upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.SfcV2Patch4 && !pending.Upgrades.SfcV2Patch4 {
		pending.Upgrades.SfcV2Patch4 = true
		changed = true
		log.Info("Staged SfcV2Patch4 upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.ElemontPubkeyValidation && !pending.Upgrades.ElemontPubkeyValidation {
		pending.Upgrades.ElemontPubkeyValidation = true
		changed = true
		log.Info("Staged ElemontPubkeyValidation upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.SfcV2Patch5 && !pending.Upgrades.SfcV2Patch5 {
		pending.Upgrades.SfcV2Patch5 = true
		changed = true
		log.Info("Staged SfcV2Patch5 upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.SfcV2Patch6 && !pending.Upgrades.SfcV2Patch6 {
		pending.Upgrades.SfcV2Patch6 = true
		changed = true
		log.Info("Staged SfcV2Patch6 upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.SfcV2Patch7 && !pending.Upgrades.SfcV2Patch7 {
		pending.Upgrades.SfcV2Patch7 = true
		changed = true
		log.Info("Staged SfcV2Patch7 upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.SfcV2Patch8 && !pending.Upgrades.SfcV2Patch8 {
		pending.Upgrades.SfcV2Patch8 = true
		changed = true
		log.Info("Staged SfcV2Patch8 upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.SfcV2Patch9 && !pending.Upgrades.SfcV2Patch9 {
		pending.Upgrades.SfcV2Patch9 = true
		changed = true
		log.Info("Staged SfcV2Patch9 upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.SfcV2Patch10 && !pending.Upgrades.SfcV2Patch10 {
		pending.Upgrades.SfcV2Patch10 = true
		changed = true
		log.Info("Staged SfcV2Patch10 upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.PaybackV2 && !pending.Upgrades.PaybackV2 {
		pending.Upgrades.PaybackV2 = true
		changed = true
		log.Info("Staged PaybackV2 upgrade from binary rules; will activate at next epoch seal")
	}
	if hardcoded.Upgrades.PaybackV2Patch && !pending.Upgrades.PaybackV2Patch {
		pending.Upgrades.PaybackV2Patch = true
		changed = true
		log.Info("Staged PaybackV2Patch upgrade from binary rules; will activate at next epoch seal")
	}
	if changed {
		bs.DirtyRules = &pending
		store.SetBlockEpochState(bs, es)
		store.FlushBlockEpochState()
	}
	return changed
}

func newService(config Config, store *Store, blockProc BlockProc, engine lachesis.Consensus, dagIndexer *vecmt.Index, newTxPool func(evmcore.StateReader) TxPool) (*Service, error) {
	svc := &Service{
		config:             config,
		blockProcTasksDone: make(chan struct{}),
		Name:               fmt.Sprintf("Node-%d", cryptoRandIntn(1<<31)),
		store:              store,
		engine:             engine,
		blockProcModules:   blockProc,
		dagIndexer:         dagIndexer,
		engineMu:           new(sync.RWMutex),
		uniqueEventIDs:     uniqueID{new(big.Int)},
		procLogger:         proclogger.NewLogger(),
		Instance:           logger.New("gossip-service"),
	}

	svc.blockProcTasks = workers.New(new(sync.WaitGroup), svc.blockProcTasksDone, 1)

	// load epoch DB
	svc.store.loadEpochStore(svc.store.GetEpoch())
	es := svc.store.getEpochStore(svc.store.GetEpoch())
	svc.dagIndexer.Reset(svc.store.GetValidators(), es.table.DagIndex, func(id hash.Event) dag.Event {
		e := svc.store.GetEvent(id)
		// Return a plain nil: a nil *inter.Event inside a dag.Event is not == nil,
		// so lachesis-base would treat the missing event as present and panic.
		if e == nil {
			return nil
		}
		return e
	})
	// Initialize the dag indexer's Elemont flag from the *stored* rules,
	// which reflects the consensus rules currently in effect. If Elemont is
	// staged in DirtyRules but not yet sealed, the value here is still false;
	// switchEpochTo in c_event_callbacks.go re-applies SetElemont with the
	// post-seal value when DirtyRules takes effect, keeping the indexer in
	// lockstep with the in-effect rules. Update both call sites together.
	svc.dagIndexer.SetElemont(store.GetRules().Upgrades.Elemont)

	// load caches for mutable values to avoid race condition
	svc.store.GetBlockEpochState()
	svc.store.GetHighestLamport()
	svc.store.GetLastBVs()
	svc.store.GetLastEVs()
	svc.store.GetLlrState()
	svc.store.GetUpgradeHeights()
	svc.store.GetGenesisID()
	netVerStore := verwatcher.NewStore(store.table.NetworkVersion)
	netVerStore.GetNetworkVersion()
	netVerStore.GetMissedVersion()

	// create GPO
	svc.gpo = gasprice.NewOracle(svc.config.GPO)

	// create checkers
	net := store.GetRules()
	txSigner := gsignercache.Wrap(types.LatestSignerForChainID(new(big.Int).SetUint64(net.NetworkID)))
	svc.heavyCheckReader.Store = store
	svc.heavyCheckReader.Pubkeys.Store(readEpochPubKeys(svc.store, svc.store.GetEpoch()))                                                                  // read pub keys of current epoch from DB
	svc.gasPowerCheckReader.Ctx.Store(NewGasPowerContext(svc.store, svc.store.GetValidators(), svc.store.GetEpoch(), net.Economy, net.Upgrades.Podgorica)) // read gaspower check data from DB
	// FeeRefundActive is initialized from the *stored* (in-effect) Podgorica
	// flag, not from staged DirtyRules. This is intentional: pre-seal blocks
	// processed in the staging window are executed under stored rules, where
	// payback computation is gated by Podgorica=false (see payback_cache.go
	// resolveContractAddress) and produces nil receipt.FeeRefund. A nil
	// FeeRefund encodes to the same RLP bytes regardless of this atomic.
	// block_processor.sealEpochIfNeeded re-flips the atomic at the same seal
	// that activates Podgorica on consensus rules, keeping it in lockstep
	// with the in-effect rules so the first block whose receipts may carry a
	// non-nil FeeRefund encodes them correctly.
	types.FeeRefundActive.Store(net.Upgrades.Podgorica)
	// Propagate upgrade flags from hardcoded binary rules by staging them as
	// pending DirtyRules on the block state. The sealer applies DirtyRules at
	// the next epoch seal, which triggers the false→true Upgrades transitions
	// that block_processor.go needs to install side effects (notably the SFC
	// V2 bytecode swap). Writing the new flags directly into es.Rules here
	// would defeat that transition guard and silently leave on-chain side
	// effects unapplied on a binary upgrade.
	stageHardcodedUpgrades(store)
	svc.checkers = makeCheckers(config.HeavyCheck, txSigner, &svc.heavyCheckReader, &svc.gasPowerCheckReader, svc.store)

	// create tx pool
	stateReader := svc.GetEvmStateReader()
	svc.txpool = newTxPool(stateReader)

	// init dialCandidates
	dnsclient := dnsdisc.NewClient(dnsdisc.Config{})
	var err error
	svc.operaDialCandidates, err = dnsclient.NewIterator(config.OperaDiscoveryURLs...)
	if err != nil {
		return nil, err
	}
	svc.snapDialCandidates, err = dnsclient.NewIterator(config.SnapDiscoveryURLs...)
	if err != nil {
		return nil, err
	}

	// create protocol manager
	svc.handler, err = newHandler(handlerConfig{
		config:   config,
		notifier: &svc.feed,
		txpool:   svc.txpool,
		engineMu: svc.engineMu,
		checkers: svc.checkers,
		s:        store,
		process: processCallback{
			Event: func(event *inter.EventPayload) error {
				done := svc.procLogger.EventConnectionStarted(event, false)
				defer done()
				return svc.processEvent(event)
			},
			SwitchEpochTo:    svc.SwitchEpochTo,
			PauseEvmSnapshot: svc.PauseEvmSnapshot,
			BVs:              svc.ProcessBlockVotes,
			BR:               svc.ProcessFullBlockRecord,
			EV:               svc.ProcessEpochVote,
			ER:               svc.ProcessFullEpochRecord,
		},
	})
	if err != nil {
		return nil, err
	}

	rpc.SetExecutionTimeLimit(config.RPCTimeout)

	// create API backend
	svc.EthAPI = &EthAPIBackend{false, svc, stateReader, txSigner, config.AllowUnprotectedTxs}

	svc.verWatcher = verwatcher.New(netVerStore)
	svc.tflusher = svc.makePeriodicFlusher()

	// create quota cache
	paybackStore := NewPaybackStore(svc.store)
	svc.paybackCache, err = payback.NewPaybackCache(paybackStore, svc.store.GetRules().Economy.QuotaCacheMaxAddresses)
	if err != nil {
		return nil, fmt.Errorf("failed to create payback cache: %w", err)
	}

	return svc, nil
}

// makeCheckers builds event checkers
func makeCheckers(heavyCheckCfg heavycheck.Config, txSigner types.Signer, heavyCheckReader *HeavyCheckReader, gasPowerCheckReader *GasPowerCheckReader, store *Store) *eventcheck.Checkers {
	// create signatures checker
	heavyCheck := heavycheck.New(heavyCheckCfg, heavyCheckReader, txSigner)

	// create gaspower checker
	gaspowerCheck := gaspowercheck.New(gasPowerCheckReader)

	return &eventcheck.Checkers{
		Basiccheck:    basiccheck.New(),
		Epochcheck:    epochcheck.New(store),
		Parentscheck:  parentscheck.New(),
		Heavycheck:    heavyCheck,
		Gaspowercheck: gaspowerCheck,
	}
}

// makePeriodicFlusher makes PeriodicFlusher
func (s *Service) makePeriodicFlusher() PeriodicFlusher {
	// Normally the diffs are committed by message processing. Yet, since we have async EVM snapshots generation,
	// we need to periodically commit its data
	return PeriodicFlusher{
		period: 10 * time.Millisecond,
		callback: PeriodicFlusherCallaback{
			busy: func() bool {
				// try to lock engineMu/blockProcWg pair as rarely as possible to not hurt
				// events/blocks pipeline concurrency
				return atomic.LoadUint32(&s.eventBusyFlag) != 0 || atomic.LoadUint32(&s.blockBusyFlag) != 0
			},
			commitNeeded: func() bool {
				// use slightly higher size threshold to avoid locking the mutex/wg pair and hurting events/blocks concurrency
				// PeriodicFlusher should mostly commit only data generated by async EVM snapshots generation
				return s.store.isCommitNeeded(1200, 1000)
			},
			commit: func() {
				s.engineMu.Lock()
				defer s.engineMu.Unlock()
				// Note: blockProcWg.Wait() is already called by s.commit
				if s.store.isCommitNeeded(1200, 1000) {
					s.commit(false)
				}
			},
		},
		wg:   sync.WaitGroup{},
		quit: make(chan struct{}),
	}
}

func (s *Service) EmitterWorld(signer valkeystore.SignerI) emitter.World {
	return emitter.World{
		External: &emitterWorld{
			emitterWorldProc: emitterWorldProc{s},
			emitterWorldRead: emitterWorldRead{s.store},
			WgMutex:          wgmutex.New(s.engineMu, &s.blockProcWg),
		},
		TxPool:   s.txpool,
		Signer:   signer,
		TxSigner: s.EthAPI.signer,
	}
}

// RegisterEmitter must be called before service is started
func (s *Service) RegisterEmitter(em *emitter.Emitter) {
	s.emitters = append(s.emitters, em)
}

// MakeProtocols constructs the P2P protocol definitions for `opera`.
func MakeProtocols(svc *Service, backend *handler, disc enode.Iterator) []p2p.Protocol {
	protocols := make([]p2p.Protocol, len(ProtocolVersions))
	for i, version := range ProtocolVersions {
		version := version // Closure

		protocols[i] = p2p.Protocol{
			Name:    ProtocolName,
			Version: version,
			Length:  protocolLengths[version],
			Run: func(p *p2p.Peer, rw p2p.MsgReadWriter) error {
				// wait until handler has started
				backend.started.Wait()
				peer := newPeer(version, p, rw, backend.config.Protocol.PeerCache)
				defer peer.Close()

				select {
				case <-backend.quitSync:
					return p2p.DiscQuitting
				default:
					backend.wg.Add(1)
					defer backend.wg.Done()
					return backend.handle(peer)
				}
			},
			NodeInfo: func() interface{} {
				return backend.NodeInfo()
			},
			PeerInfo: func(id enode.ID) interface{} {
				if p := backend.peers.Peer(id.String()); p != nil {
					return p.Info()
				}
				return nil
			},
			Attributes:     []enr.Entry{currentENREntry(svc)},
			DialCandidates: disc,
		}
	}
	return protocols
}

// Protocols returns protocols the service can communicate on.
func (s *Service) Protocols() []p2p.Protocol {
	protos := append(
		MakeProtocols(s, s.handler, s.operaDialCandidates),
		snap.MakeProtocols((*snapHandler)(s.handler), s.snapDialCandidates)...)
	return protos
}

// APIs returns api methods the service wants to expose on rpc channels.
func (s *Service) APIs() []rpc.API {
	apis := ethapi.GetAPIs(s.EthAPI)

	apis = append(apis, []rpc.API{
		{
			Namespace: "eth",
			Version:   "1.0",
			Service:   NewPublicEthereumAPI(s),
			Public:    true,
		}, {
			Namespace: "eth",
			Version:   "1.0",
			Service:   filters.NewPublicFilterAPI(s.EthAPI, s.config.FilterAPI),
			Public:    true,
		}, {
			Namespace: "eth",
			Version:   "1.0",
			Service:   snapsync.NewPublicDownloaderAPI(s.handler.snapLeecher, s.eventMux),
			Public:    true,
		}, {
			Namespace: "net",
			Version:   "1.0",
			Service:   s.netRPCService,
			Public:    true,
		},
	}...)

	return apis
}

// Start method invoked when the node is ready to start the service.
func (s *Service) Start() error {
	s.gpo.Start(&GPOBackend{s.store, s.txpool})
	// start tflusher before starting snapshots generation
	s.tflusher.Start()
	// start snapshots generation
	if s.store.evm.IsEvmSnapshotPaused() && !s.config.AllowSnapsync {
		return errors.New("cannot halt snapsync and start fullsync")
	}
	s.RecoverEVM()
	// CONSENSUS-CRITICAL (audit A1/T2): rebuild the volatile PaybackUsedMap for
	// the current epoch before the engine (engine.Bootstrap → GetConsensusCallbacks)
	// hands s.paybackCache to the live block processor. Without this, the first
	// new block sealed after a mid-epoch restart would read quotaUsed=0 and seal a
	// different block.Root than non-restarted peers. Must run after RecoverEVM
	// (so the trailing EVM state exists) and before any forward sealing.
	s.WarmUpPaybackCache()
	root := s.store.GetBlockState().FinalizedStateRoot
	if !s.store.evm.HasStateDB(root) {
		if !s.config.AllowSnapsync {
			return errors.New("fullsync isn't possible because state root is missing")
		}
		root = hash.Zero
	}
	_ = s.store.GenerateSnapshotAt(common.Hash(root), true)

	// start blocks processor
	s.blockProcTasks.Start(1)

	// start p2p
	StartENRUpdater(s, s.p2pServer.LocalNode())
	s.handler.Start(s.p2pServer.MaxPeers)

	// start emitters
	for _, em := range s.emitters {
		em.Start()
	}

	s.verWatcher.Start()

	if s.haltCheck != nil && s.haltCheck(s.store.GetEpoch(), s.store.GetEpoch(), s.store.GetBlockState().LastBlock.Time.Time()) {
		// halt syncing
		atomic.StoreUint32(&s.stopped, 1)
	}

	return nil
}

// WaitBlockEnd waits until parallel block processing is complete (if any)
func (s *Service) WaitBlockEnd() {
	s.blockProcWg.Wait()
}

// Stop method invoked when the node terminates the service.
func (s *Service) Stop() error {
	defer log.Info("VinuChain service stopped")
	s.verWatcher.Stop()
	for _, em := range s.emitters {
		em.Stop()
	}

	// Stop all the peer-related stuff first.
	s.operaDialCandidates.Close()
	s.snapDialCandidates.Close()

	s.handler.Stop()
	s.feed.scope.Close()
	s.eventMux.Stop()
	s.gpo.Stop()
	// it's safe to stop tflusher only before locking engineMu
	s.tflusher.Stop()

	// flush the state at exit, after all the routines stopped
	s.engineMu.Lock()
	defer s.engineMu.Unlock()
	atomic.StoreUint32(&s.stopped, 1)

	s.blockProcWg.Wait()
	close(s.blockProcTasksDone)
	s.store.evm.Flush(s.store.GetBlockState())
	return s.store.Commit()
}

// AccountManager return node's account manager
func (s *Service) AccountManager() *accounts.Manager {
	return s.accountManager
}
