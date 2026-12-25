# Design note: a protocol-level first-transaction bootstrap

**Status:** research note, awaiting the owner's decision (see the last section).
**Tracking issue:** [#27](https://github.com/VinuChain/VinuChain/issues/27).
**Scope:** whether VinuChain should let a wallet with a zero VC balance send its
first transaction(s), with the node settling gas on chain, as Sonic's Gas
Subsidies feature does. The note covers what that would cost and risk, and
whether it fits the project's rule that there is no relayer and no
sponsorship budget.

This note decides nothing. It sets out the options so the owner can choose to
pursue, defer or reject.

---

## 1. Summary

- **Sonic's feature is a sponsorship system.** A transaction with a gas price of
  zero asks for sponsorship. The node asks an on-chain registry contract whether
  a fund covers it. If one does, the node runs the transaction and then appends
  an internal transaction that deducts the fee from that fund, and the fund
  burns it. Sonic's "bootstrap" is one fund category in that registry. It covers
  a sender's first three transactions (nonce below 3), but only while someone
  keeps the fund topped up. When this note was written, a read-only query on
  Sonic mainnet showed the bootstrap fund unable to cover even a 1-wei fee
  (section 2.4).
- **VinuChain today requires gas up front.** Both the transaction pool and the
  state transition reject a sender whose liquid balance is below
  `gas × gasPrice`. VinuChain's payback quota refunds fees only *after*
  execution, so even an address with quota must first hold enough liquid VC to
  pay (section 3).
- **A free first transaction moves the cost to someone else.** A fund-backed
  bootstrap (Sonic's model) needs a sponsor to deposit funds, which conflicts
  with the no-sponsorship rule. A network-absorbed bootstrap has no sponsor:
  the network bears the cost as block space, validator reward and fee burn, and
  every freshly generated key becomes eligible, which is an open Sybil and spam
  surface. Whether that counts as sponsorship is an interpretation only the
  owner can make. Keeping today's model costs nothing but leaves the problem
  unsolved (section 4).
- **Both bootstrap designs cover gas only.** A zero-balance sender still cannot
  transfer a positive amount of VC (section 4).
- **It is a consensus change.** It touches the transaction pool, event
  validation, the emitter, block processing, receipt and reward accounting, the
  payback accounting and RPC simulation. It needs a coordinated network upgrade
  with every validator on the new release (section 5).

---

## 2. How Sonic's Gas Subsidies work (verified)

All Sonic code references are to the public client repository
[`0xsoniclabs/sonic`](https://github.com/0xsoniclabs/sonic) at release tag
[`v2.2.8`](https://github.com/0xsoniclabs/sonic/tree/v2.2.8), which points to
commit
[`5ae49e1579868f925942187912c1125adcfaea53`](https://github.com/0xsoniclabs/sonic/commit/5ae49e1579868f925942187912c1125adcfaea53).

### 2.1 Release and activation

- The feature shipped in client **v2.1.2** ("Added Gas Subsidy support",
  [`changelog.md:99-101`](https://github.com/0xsoniclabs/sonic/blob/v2.2.8/changelog.md#L99-L101),
  2 Oct 2025). Later releases tuned it. v2.1.3 reduced "overhead produced by
  handling of sponsored transactions by the transaction pool under heavy load"
  (line 95), and v2.2.0 "Fixed rewards attribution of subsidized transactions"
  (line 66).
- It is gated by the network rule `Upgrades.GasSubsidies`
  ([`opera/rules.go:239-252`](https://github.com/0xsoniclabs/sonic/blob/v2.2.8/opera/rules.go#L239-L252)).
  The rule text says it "MUST ONLY BE ENABLED WHEN ALL NODES ARE RUNNING V2.1.2
  OR LATER", and that changes take effect at the next epoch.
- On Sonic mainnet (chain ID 146), `eth_getRules("latest")` on the public RPC
  reports `"GasSubsidies": true` (read on 25 Dec 2026).

### 2.2 Mechanism

1. **Request.** A transaction asks for sponsorship when it is not internal, has
   a recipient (it is not a contract creation), and has a gas price of zero
   (`IsSponsorshipRequest`,
   [`subsidies.go:37-42`](https://github.com/0xsoniclabs/sonic/blob/v2.2.8/gossip/blockproc/subsidies/subsidies.go#L37-L42)).
2. **Eligibility.** The node calls the registry's `getGasConfig()` and then
   `chooseFund(from, to, value, nonce, callData, fee)`. Here `fee` is the base
   fee × (gas limit + overhead), and the overhead is the larger of the two
   configured overheads when the registry reports separate ones for each mode
   (`IsCovered`,
   [`subsidies.go:53-87`](https://github.com/0xsoniclabs/sonic/blob/v2.2.8/gossip/blockproc/subsidies/subsidies.go#L53-L87)).
   The transaction pool runs the same check before it admits a sponsorship
   request. Brio transaction-bundle envelopes are the exception: they are
   validated separately (`validateSponsoredTransactions`,
   [`evmcore/tx_validation.go:449-458`](https://github.com/0xsoniclabs/sonic/blob/v2.2.8/evmcore/tx_validation.go#L449-L458)).
3. **Execution.** The block processor runs the sponsored transaction without
   the base-fee check, then runs the post-transactions built for it
   (`runSponsoredTransactionInternal`,
   [`evmcore/state_processor.go:432-532`](https://github.com/0xsoniclabs/sonic/blob/v2.2.8/evmcore/state_processor.go#L432-L532)).
   It reserves block gas and size for that extra transaction up front, and
   since the Brio upgrade it rolls the pair back atomically if settlement fails.
4. **Settlement.** For a fund-backed sponsorship the node appends an internal
   transaction, sent from the zero address with a gas price of zero, that calls
   `deductFees(fundId, (gasUsed + overhead) × baseFee)` on the registry
   (`GetPostTransactions`,
   [`subsidies.go:152`](https://github.com/0xsoniclabs/sonic/blob/v2.2.8/gossip/blockproc/subsidies/subsidies.go#L152)).
5. **Gas only, not value.** A sponsored transaction may carry a value transfer,
   but "the sender must still have enough balance to cover the value transfer"
   ([`evmcore/tx_validation.go:389-396`](https://github.com/0xsoniclabs/sonic/blob/v2.2.8/evmcore/tx_validation.go#L389-L396)).
6. **Modes.** The v2.2.8 client recognises four registry answers: not covered,
   fund-backed, network-sponsored, and network-sponsored with tracking. For
   network-sponsored, the code comment says "No post-execution call is
   appended; the cost is absorbed by block producers"
   ([`subsidies.go:318-319`](https://github.com/0xsoniclabs/sonic/blob/v2.2.8/gossip/blockproc/subsidies/subsidies.go#L318-L319)).
   Sonic's design document for these modes describes two safeguard models
   ([`network_sponsorships.md:14-26`](https://github.com/0xsoniclabs/sonic/blob/v2.2.8/gossip/blockproc/subsidies/network_sponsorships.md#L14-L26)).
   Without tracking, "Access control and rate limiting are handled entirely
   off-chain": the registry is governed so that it returns the
   network-sponsored answer "only for permitted senders, recipients, or call
   patterns". With tracking, the node reports each sponsored fee to the
   registry, which can then enforce on-chain rate limits and quotas and reject
   later requests.
   A registry that returns a bare 32-byte fund ID (the older format) can only
   express "not covered" or "fund-backed"
   (`parseChooseFundResult`,
   [`subsidies.go:487`](https://github.com/0xsoniclabs/sonic/blob/v2.2.8/gossip/blockproc/subsidies/subsidies.go#L487)).

### 2.3 The deployed registry and its bootstrap fund

- The registry sits at the fixed address
  `0x7d0E23398b6CA0eC7Cdb5b5Aad7F1b11215012d2`
  ([`registry/registry.go:65-67`](https://github.com/0xsoniclabs/sonic/blob/v2.2.8/gossip/blockproc/subsidies/registry/registry.go#L65-L67)).
  That address is an ERC-1967 proxy. Its implementation slot points to
  [`0xb10a2d5292cd19ad4fc729939d368c032c5a8998`](https://sonicscan.org/address/0xb10a2d5292cd19ad4fc729939d368c032c5a8998#code),
  whose source (`contracts/sfc/SubsidiesRegistry.sol`, Solidity 0.8.27) is
  verified on SonicScan.
- The deployed implementation uses the older format: `chooseFund` returns a
  bare fund ID. It cannot answer "network-sponsored", so on mainnet every
  subsidy is fund-backed.
- The deployed `chooseFund` checks fund categories in this order: account and
  nonce, account and operation, ERC-20 approval, operation, **bootstrap**,
  contract, and account. It returns the first fund whose balance is at least
  the fee. While the registry is paused it returns `bytes32(0)`, which the
  client reads as "not covered".
- `bootstrapSponsorshipFundId(nonce)` returns the single shared fund
  `keccak256("b")` when `nonce < 3`. Its doc comment says "Bootstrap
  sponsorships cover the first few transactions from a new account. This allows
  new users to get started without having to acquire native tokens first."
- `deductFees` can only be called from an internal transaction
  (`msg.sender == address(0)`). It subtracts the fee from the fund and burns it
  through the SFC (`SFC.burnNativeTokens`). Sponsors put money in, and that
  money is burned as users spend it.
- The deployed `getGasConfig()` returns the older three-field format: 100,000
  gas for `chooseFund`, 100,000 gas for `deductFees`, and an **overhead charge
  of 250,000 gas** per sponsored transaction. That overhead is about 12 times
  the 21,000 gas of a plain transfer.

### 2.4 Live check of the bootstrap fund

These calls are read-only and need no account or key. They were made against
Sonic's public RPC with the block argument pinned to block 84,582,689
(`0x50aa121`). The `getGasConfig()`, `eth_getCode` and implementation-slot
reads in section 2.3 used `latest` on the same day.

| Call (at block 84,582,689) | Result |
|---|---|
| `paused()` on the registry | `false` |
| `chooseFund(from=0x1111…1111, to=0x2222…2222, value=0, nonce=0, data="", fee=1 wei)` | `bytes32(0)`: not covered |
| the same with `fee = 1e9` wei and with `fee = 1e12` wei | `bytes32(0)`: not covered |

A nonce-0 sender falls through to the bootstrap category whenever the earlier
categories have no fund. The registry was not paused, yet even a 1-wei fee was
not covered, so at that block the bootstrap fund held less than 1 wei. Sonic
has the protocol machinery, but the bootstrap only works while somebody pays
into it.

### 2.5 The app-level alternative Sonic documents

Sonic's documentation on
[fee subsidies](https://docs.soniclabs.com/technology/pectra-compatibility/fee-subsidies)
describes a separate, application-level route built on ERC-4337 account
abstraction. A paymaster contract "(not the sender) pays the bundler for the
gas used by the UserOperation", so "users do not need to hold any native
tokens". That route needs a bundler (a relayer) and a funded paymaster (a
sponsor), so it is outside the no-relayer, no-sponsorship rule by
construction.

---

## 3. What VinuChain does today

References are to this repository at `elemont` commit `183d158`.

- **Transaction pool.** A remote transaction whose fee cap is below the
  recommended tip plus the minimum gas price is rejected as
  `ErrUnderpriced`, and one whose sender balance is below `tx.Cost()` (value +
  gas price × gas limit) is rejected as `ErrInsufficientFunds`
  (`evmcore/tx_pool.go:671-690`).
- **Event validation.** Validators reject any transaction in an event whose fee
  cap is below `Economy.MinGasPrice` (`eventcheck/epochcheck/epoch_check.go:124`).
  A zero-gas-price transaction therefore cannot reach a block, even if a node
  admitted it.
- **State transition.** `buyGas` returns `ErrInsufficientFunds` when the
  sender's balance is below `gas × gasPrice`. The same function also reserves
  the transaction's gas in the block gas pool and initialises its gas counters
  (`evmcore/state_transition.go:217-231`).
- **Payback quota.** VinuChain already refunds fees at the protocol level, but
  only after execution. `refundGas` (`evmcore/state_transition.go:440`) adds
  `min(fee, availableQuota)` back to the sender, and it suppresses the refund
  while the base fee is above the configured floor
  (`evmcore/state_transition.go:467`). The quota comes from the address's stake
  in the quota contract applied to the base reward rate
  (`GetAvailablePaybackByAddress` and `calculatePayback` in
  `payback/payback_cache.go`). It is zero for any address below the minimum
  quota stake. That stake is read from the contract, not from the wallet's
  balance, and the contract accepts `stakeFor(address)`, so a third party can
  stake on a wallet's behalf.
- **Fee distribution.** For each receipt, the originating validator is
  credited the fee minus any payback refund. When the `SfcV2` and `London`
  upgrades are active, up to 30% of the base-fee portion is burned from that
  share. The burn is capped at the fee left after the payback refund
  (`gossip/blockproc/drivermodule/driver_txs.go:183-219`).

As a result, a zero-balance wallet cannot send a transaction on VinuChain.
`buyGas` needs liquid VC before execution. Payback cannot help: a fresh wallet
normally has no quota stake, and even a wallet with quota (for example through
`stakeFor`) is refunded only after it has paid.

---

## 4. Design options and the no-sponsorship rule

Options A and B let a sender with no balance pay nothing, so somebody else
bears the gas cost. They differ in who that is. Option C keeps today's model,
where the sender pays. Neither A nor B lets a zero-balance sender transfer a
positive amount of VC, because the value itself still has to come from the
sender's balance (as in Sonic, section 2.2).

### Option A: port Sonic's fund-backed registry

Add a `GasSubsidies`-style upgrade flag, a system registry contract, and the
transaction pool, event-check and block-processor paths from section 2. A
bootstrap fund would cover nonces below N.

- **Who pays:** whoever deposits into the bootstrap fund.
- **Rule fit:** it does not fit. Funding the registry *is* a sponsorship
  budget. With nobody funding it, the feature works for no one, as the empty
  Sonic bootstrap fund shows (section 2.4).
- **Risks:** the fund caps how much sponsored gas is spent, but not who spends
  it. Fresh keys cost nothing to generate, so one actor can drain a shared
  bootstrap fund and leave real new users with nothing. The fund also does not
  bound admission work. Every sponsorship request that passes the pool's
  basic checks and reaches the eligibility check costs EVM calls to the
  registry (`getGasConfig()` and `chooseFund()`), whether or not it is
  covered. Sonic had to reduce
  transaction-pool overhead for sponsored transactions "under heavy load"
  (section 2.1). Option A would still need resource limits on admission and on
  bootstrap gas per block.

### Option B: network-absorbed bootstrap (no fund)

A proposed VinuChain policy: let a zero-gas-price transaction with nonce below
N run with its fee waived. It borrows only the settlement behaviour of Sonic's
"network-sponsored" mode, where no fee is charged and nothing is appended. It
does not copy that mode's eligibility model. In Sonic, a governed registry
decides who qualifies, with rate limits enforced off-chain or, with tracking,
on-chain by the registry (section 2.2), and Sonic's
deployed registry cannot express that mode at all (section 2.3). A purely
nonce-based rule has neither safeguard.

- **Who pays:** the network, in four ways. The transactions use execution,
  storage and block space. When blocks are full, they displace paying
  transactions. The originating validator gets no fee for them. And no base-fee
  portion is burned for them. The last two are real losses only to the extent
  that the transactions would otherwise have been sent and paid for. Nobody
  deposits money and no relayer is involved.
- **Rule fit:** it arguably fits the letter of the rule, since there is no
  sponsor budget and no relayer. It is still a subsidy, paid by the network
  instead of by a named sponsor. The owner must decide whether that counts as
  "sponsorship".
- **Main risk: Sybil spam.** Generating a key costs nothing, so every new key
  gets N free transactions. Without a fund to run dry, the only limits are
  protocol caps the design would have to add: a per-block and per-epoch gas
  budget for bootstrap transactions, a low gas-limit ceiling per bootstrap
  transaction, and possibly a whitelist of allowed targets. With tight caps,
  spammers can still fill the bootstrap budget and crowd out real new users.
  Loose caps make the free lane a cheap way to load the network.
- **Interaction with payback and rewards.** A waived fee must not count as
  payback-quota usage, must not be refunded through `refundGas`, and must
  credit and burn nothing in the receipt accounting. That accounting is
  consensus-critical and is computed in every block, so the change needs the
  same determinism testing the payback path has (restart and replay included).

### Option C: no protocol change

Keep the current model. A new user receives a small amount of VC with their
first funds (exchange withdrawal, bridge, or a transfer from a friend). A wallet
or exchange can do this at its own cost, outside the protocol. This option
needs no consensus change and has no protocol cost. The first-transaction
problem stays, and the network does nothing to solve it.

### Comparison

| | A: fund-backed | B: network-absorbed | C: no change |
|---|---|---|---|
| Zero-balance first tx works (gas only) | only while funded and not drained | yes, within caps | no |
| Fits no-sponsorship rule | no | owner's interpretation | yes |
| Consensus change / network upgrade | yes | yes | no |
| Ongoing cost | sponsor deposits (burned) | block space, displaced paying txs, forgone validator fees and burn | none |
| Sybil / spam exposure | spending capped by the fund; fund drain and admission load need separate limits | bounded only by protocol caps | none added |

---

## 5. What a node-level bootstrap would cost and risk

**Engineering scope (options A and B).** The change would touch:

- `evmcore/tx_pool.go`: admitting zero-price transactions;
- `eventcheck/epochcheck`: relaxing the `MinGasPrice` check for eligible
  transactions;
- emitter selection and ordering. Today the emitter takes `Pending(true)`
  (`gossip/emitter/emitter.go:239`). For non-local accounts this truncates
  each sender's nonce-ordered list at the first transaction whose effective
  tip is too low (`evmcore/tx_pool.go:542-565`). It then builds the
  price-ordered set with the minimum gas price as base fee
  (`gossip/emitter/emitter.go:250`), and the pinned go-vinu
  `NewTransactionsByPriceAndNonce` drops any account whose head transaction's
  fee cap is below that base fee
  ([`core/types/transaction.go:566-576`](https://github.com/VinuChain/go-vinu/blob/v1.20.26-quota/core/types/transaction.go#L566-L576)).
  Eligible zero-price transactions would need a path past both filters and an
  explicit place in the order;
- `evmcore/state_transition.go` and the block processor: waive or redirect only
  the sender's fee debit. `buyGas`'s block gas-pool reservation, gas metering,
  block gas and size limits, and the balance check for any value transfer must
  all stay in force;
- `gossip/blockproc/drivermodule/driver_txs.go`: receipt and reward accounting,
  so a waived fee credits no validator fee and burns nothing;
- `payback`: excluding waived fees from quota accounting;
- `ethapi`: so `eth_estimateGas`, `eth_call` and tracing report the same result
  as block processing;
- for option A only, a registry system contract and the internal settlement
  transaction.

Explorers and indexers would also see a new kind of transaction: zero gas
price, plus internal settlement transactions under option A.

**Rollout.** As with Sonic's rule, every validator must run the new release
before the flag turns on. A node on an older release would reject or mis-process
the new transactions. That calls for the existing coordinated-upgrade process
(see [`mainnet-upgrade-runbook.md`](mainnet-upgrade-runbook.md)), fakenet and
testnet soak time, and an independent review of the consensus change.

**Cash cost.** The project's zero-budget rule limits what may be spent. It does
not prove that a future implementation would cost nothing. This note assumes
that implementation and validation would use only tooling and infrastructure
that already cost nothing extra: agent-written code, GitHub-hosted CI in this
public repository, and the existing fakenet and testnet. An external security
audit of a consensus change would normally cost money. Without one, the change
would rely on internal review and testnet soak time only, a further risk the
owner must weigh. Any implementation ticket would have to confirm its own
incremental cost before work starts.

**Operational risk.** A free lane in the transaction pool is a denial-of-service
target. Sonic shipped a follow-up release to cut the pool's overhead for
sponsored transactions "under heavy load" (section 2.1). Each sponsorship
request that reaches the eligibility check also costs the node extra work
before admission: EVM calls to the registry (`getGasConfig()` and
`chooseFund()`) under option A, or the protocol eligibility check under
option B.

---

## 6. Sources

- Sonic client, tag v2.2.8 (commit `5ae49e1`):
  <https://github.com/0xsoniclabs/sonic/tree/v2.2.8> (files cited inline).
- Sonic changelog: <https://github.com/0xsoniclabs/sonic/blob/v2.2.8/changelog.md>
- Sonic network sponsorship design:
  <https://github.com/0xsoniclabs/sonic/blob/v2.2.8/gossip/blockproc/subsidies/network_sponsorships.md>
- Deployed registry implementation, verified source:
  <https://sonicscan.org/address/0xb10a2d5292cd19ad4fc729939d368c032c5a8998#code>
- Sonic docs, fee subsidies (ERC-4337 route):
  <https://docs.soniclabs.com/technology/pectra-compatibility/fee-subsidies>
- Sonic public RPC (`https://rpc.soniclabs.com`), read-only calls on
  25 Dec 2026:
  - at `latest`: `eth_getRules`, `eth_getCode` and `eth_getStorageAt` on the
    proxy (ERC-1967 implementation slot), and `eth_call` of `getGasConfig()`;
  - pinned to block 84,582,689: `eth_call` of `paused()` and `chooseFund(...)`.
- VinuChain node, this repository at `elemont` `183d158` (files cited inline),
  and its pinned go-vinu dependency at
  [`v1.20.26-quota`](https://github.com/VinuChain/go-vinu/tree/v1.20.26-quota).

---

## 7. Owner decision (acceptance criterion)

The owner records one of the following as their own comment on
[issue #27](https://github.com/VinuChain/VinuChain/issues/27). This note does
not choose for them, and every box below stays unticked.

- [ ] **Pursue.** Choose option A or B.
  - Option A conflicts with the no-sponsorship rule, so choosing it also
    requires the owner to authorise a change to that rule first.
  - Option B requires the owner to confirm that a network-absorbed fee waiver
    is acceptable under the rule.

  An implementation ticket, with its own cost check and upgrade plan, follows.
- [ ] **Defer.** Revisit later, for example once the chain has a spam-resistant
      way to bound a free lane, or once usage data shows how many new users
      fail at the first transaction.
- [ ] **Reject.** Keep option C. The first transaction stays paid by the user,
      and onboarding is left to wallets and exchanges.
