// SPDX-License-Identifier: MIT
pragma solidity ^0.8.24;

/// @title CastleVaultPQ2
/// @notice Castlekeep's quantum-resistant vault for the EVM test networks.
/// The rules are CastleVault's: every trade is a new state (nonce, userAmount)
/// both sides sign; settling needs a separate settle signature from both;
/// during an exit window only a state with a higher nonce replaces the one
/// submitted before; with no state submitted, each side gets its deposit back.
///
/// The difference: every signature that can move the vault (a state, a
/// settlement, an exit request) is a one-time hash-based signature, checked
/// against a 32-byte key each side registers when the vault opens. Breaking
/// ECDSA (for example with a large quantum computer) doesn't let anyone sign
/// for the vault; that needs breaking keccak256.
///
/// Signatures: WOTS+ one-time keys (Winternitz 16, keccak256) in a Merkle tree
/// of 1,024, in the style of XMSS (console/pqsig.go makes them). Our own
/// build, not a certified implementation.
///
/// Limits: payouts go to the ordinary addresses that opened and funded the
/// vault, and gas is paid from ordinary addresses, so coins outside the vault
/// are not protected.
///
/// This replaces CastleVaultPQ, for one reason. There, closing a vault pays
/// both sides in one go, and if one address refuses its coins (an address can be
/// given code that does), the other side isn't paid either: an exchange could
/// have kept a user's coins locked up for good. Here a payment that's refused
/// is written down for that address alone (owed), which can collect it later,
/// and the other side gets its coins as usual.
///
/// Vault numbers start at 1,000,000, so a vault's number says which of the two
/// contracts it's in.
///
/// TEST NETWORKS ONLY. Not audited.
contract CastleVaultPQ2 {
    uint256 internal constant HEIGHT = 10; // 1,024 one-time keys per book
    uint256 internal constant LEN = 67; // hash chains per one-time key
    uint256 internal constant SIG_LEN = 64 + LEN * 32 + HEIGHT * 32;

    struct Vault {
        address user; // payouts to the user go here
        address exchange; // payouts to the exchange go here; only it can fund
        uint256 amount; // wei locked in total
        uint256 userDeposit; // wei the user put in
        uint256 exchangeDeposit; // wei the exchange put in (buying capacity)
        uint64 exitDelay; // seconds
        uint64 exitStart; // 0 = no exit requested
        uint64 bestNonce; // highest nonce submitted during the exit window
        uint256 bestUser; // user's share in that state
        bool hasBest;
        bool closed;
    }

    /// The public keys (Merkle roots) of each side's book of one-time keys.
    struct Keys {
        bytes32 user;
        bytes32 exchange;
    }

    mapping(uint256 => Vault) public vaults;
    mapping(uint256 => Keys) public keys;
    mapping(address => uint256) public owed; // payments an address refused
    uint256 public nextId = 1_000_000;

    uint256 internal constant PAY_GAS = 30_000; // for an address with code (an ordinary one needs none)

    event Opened(uint256 indexed id, address user, address exchange, uint256 amount, uint64 exitDelay);
    event Funded(uint256 indexed id, uint256 exchangeAmount);
    event Settled(uint256 indexed id, uint64 nonce, uint256 userAmount, uint256 exchangeAmount);
    event ExitRequested(uint256 indexed id, address by, uint64 deadline);
    event StateSubmitted(uint256 indexed id, address by, uint64 nonce, uint256 userAmount);
    event Finalized(uint256 indexed id, uint256 userAmount, uint256 exchangeAmount);
    event Owed(uint256 indexed id, address to, uint256 amount);
    event Withdrawn(address indexed from, address to, uint256 amount);

    function open(address exchange, uint64 exitDelay, bytes32 userKey, bytes32 exchangeKey)
        external
        payable
        returns (uint256 id)
    {
        require(msg.value > 0, "nothing locked");
        require(exchange != address(0) && exchange != msg.sender, "bad exchange address");
        require(exitDelay >= 60, "exit delay too short");
        require(userKey != bytes32(0) && exchangeKey != bytes32(0) && userKey != exchangeKey, "bad keys");
        id = nextId++;
        vaults[id] = Vault(msg.sender, exchange, msg.value, msg.value, 0, exitDelay, 0, 0, 0, false, false);
        keys[id] = Keys(userKey, exchangeKey);
        emit Opened(id, msg.sender, exchange, msg.value, exitDelay);
    }

    /// The exchange locks its own coins so the user can buy from it.
    function fund(uint256 id) external payable {
        Vault storage v = vaults[id];
        require(msg.sender == v.exchange, "only the exchange can add buying capacity");
        require(msg.value > 0, "nothing locked");
        require(!v.closed, "vault is closed");
        require(v.exitStart == 0, "an exit is in progress");
        v.exchangeDeposit += msg.value;
        v.amount += msg.value;
        emit Funded(id, msg.value);
    }

    /// The message both parties sign for a state.
    function stateHash(uint256 id, uint64 nonce, uint256 userAmount) public view returns (bytes32) {
        return keccak256(abi.encodePacked("castlekeep-state", block.chainid, address(this), id, nonce, userAmount));
    }

    /// The message both parties sign to settle (separate from stateHash).
    function settleHash(uint256 id, uint64 nonce, uint256 userAmount) public view returns (bytes32) {
        return keccak256(abi.encodePacked("castlekeep-settle", block.chainid, address(this), id, nonce, userAmount));
    }

    /// The message a side signs to start the exit window.
    function exitHash(uint256 id) public view returns (bytes32) {
        return keccak256(abi.encodePacked("castlekeep-exit", block.chainid, address(this), id));
    }

    function _check(uint256 id, bytes32 message, uint256 userAmount, bytes calldata us, bytes calldata es)
        internal
        view
    {
        require(userAmount <= vaults[id].amount, "split is larger than the vault");
        Keys storage k = keys[id];
        require(verify(k.user, message, us), "missing a valid user signature");
        require(verify(k.exchange, message, es), "missing a valid exchange signature");
    }

    /// Cooperative close: both signed the settle message for this split.
    function settle(uint256 id, uint64 nonce, uint256 userAmount, bytes calldata us, bytes calldata es) external {
        Vault storage v = vaults[id];
        require(v.user != address(0), "no such vault");
        require(!v.closed, "vault is closed");
        require(v.exitStart == 0, "an exit is in progress; submit a state instead");
        _check(id, settleHash(id, nonce, userAmount), userAmount, us, es);
        emit Settled(id, nonce, userAmount, v.amount - userAmount);
        _payout(v, id, userAmount);
    }

    /// Either side starts the exit window with a one-time signature on
    /// exitHash(id). Anyone may send it (and pay the gas).
    function requestExit(uint256 id, bool byExchange, bytes calldata sig) external {
        Vault storage v = vaults[id];
        require(v.user != address(0), "no such vault");
        require(!v.closed, "vault is closed");
        require(v.exitStart == 0, "an exit was already requested");
        Keys storage k = keys[id];
        require(verify(byExchange ? k.exchange : k.user, exitHash(id), sig), "missing a valid exit signature");
        v.exitStart = uint64(block.timestamp);
        emit ExitRequested(id, byExchange ? v.exchange : v.user, v.exitStart + v.exitDelay);
    }

    /// During the window, submit a signed state. Only newer states replace older ones.
    function submitState(uint256 id, uint64 nonce, uint256 userAmount, bytes calldata us, bytes calldata es)
        external
    {
        Vault storage v = vaults[id];
        require(!v.closed, "vault is closed");
        require(v.exitStart != 0, "no exit has been requested");
        require(block.timestamp < uint256(v.exitStart) + v.exitDelay, "the exit window has ended");
        require(!v.hasBest || nonce > v.bestNonce, "a newer state was already submitted");
        _check(id, stateHash(id, nonce, userAmount), userAmount, us, es);
        v.bestNonce = nonce;
        v.bestUser = userAmount;
        v.hasBest = true;
        emit StateSubmitted(id, msg.sender, nonce, userAmount);
    }

    /// After the window: pay out the newest submitted state, or refund each
    /// side its own deposit if nobody submitted one.
    function finalize(uint256 id) external {
        Vault storage v = vaults[id];
        require(!v.closed, "vault is closed");
        require(v.exitStart != 0, "no exit has been requested");
        require(block.timestamp >= uint256(v.exitStart) + v.exitDelay, "the exit window is still running");
        uint256 userAmount = v.hasBest ? v.bestUser : v.userDeposit;
        emit Finalized(id, userAmount, v.amount - userAmount);
        _payout(v, id, userAmount);
    }

    function _payout(Vault storage v, uint256 id, uint256 userAmount) internal {
        v.closed = true;
        _pay(id, v.user, userAmount);
        _pay(id, v.exchange, v.amount - userAmount);
    }

    /// Pays amount to one side. If the address refuses, the coins wait for it
    /// here (withdraw), and nobody else is held up. It gets a fixed amount of
    /// gas, and nothing it answers is read, so it can't use up what the rest of
    /// the transaction needs.
    function _pay(uint256 id, address to, uint256 amount) internal {
        if (amount == 0) return;
        bool ok;
        assembly {
            ok := call(PAY_GAS, to, amount, 0, 0, 0, 0)
        }
        if (!ok) {
            owed[to] += amount;
            emit Owed(id, to, amount);
        }
    }

    /// Collects what's owed to the sender, to an address that takes it.
    function withdraw(address payable to) external {
        uint256 amount = owed[msg.sender];
        require(amount > 0, "nothing is owed to you");
        owed[msg.sender] = 0;
        (bool ok,) = to.call{value: amount}("");
        require(ok, "payment failed");
        emit Withdrawn(msg.sender, to, amount);
    }

    /// Checks a one-time signature on message against a book's key.
    /// Signature layout (2,528 bytes): public seed (32), page number (32),
    /// 67 chain values (32 each), 10 Merkle path nodes (32 each). Every hash
    /// is keccak256(publicSeed, position, ...), where position is one word:
    /// kind << 248 | a << 64 | b << 32 | c
    ///   kind 1, chain step:  a = page, b = chain, c = step
    ///   kind 2, page's leaf: a = page                     (hashes the 67 chain ends)
    ///   kind 3, tree node:   b = height (1..10), c = index at that height
    ///   kind 4, the key:     (hashes the top node)
    function verify(bytes32 key, bytes32 message, bytes calldata sig) public pure returns (bool ok) {
        if (sig.length != SIG_LEN) return false;
        uint256 page = uint256(bytes32(sig[32:64]));
        if (page >= (1 << HEIGHT)) return false;
        assembly {
            let base := sig.offset
            let pub := calldataload(base)
            // m: [pub][position][x][y] for each hash; lb: [pub][position][67 chain ends]
            let m := mload(0x40)
            let lb := add(m, 0x60)
            mstore(m, pub)
            mstore(lb, pub)
            mstore(add(lb, 0x20), or(shl(248, 2), shl(64, page)))
            let csum := 0
            for { let i := 0 } lt(i, 67) { i := add(i, 1) } {
                let a := 0
                switch lt(i, 64)
                case 1 {
                    // digit i: the message's 4-bit digits, highest first
                    a := and(shr(sub(252, mul(i, 4)), message), 15)
                    csum := add(csum, sub(15, a))
                }
                default {
                    // checksum digits, highest first
                    a := and(shr(mul(sub(66, i), 4), csum), 15)
                }
                let x := calldataload(add(base, add(64, mul(i, 32))))
                let pos := or(or(shl(248, 1), shl(64, page)), shl(32, i))
                for { let j := a } lt(j, 15) { j := add(j, 1) } {
                    mstore(add(m, 0x20), or(pos, j))
                    mstore(add(m, 0x40), x)
                    x := keccak256(m, 0x60)
                }
                mstore(add(lb, add(0x40, mul(i, 32))), x)
            }
            let node := keccak256(lb, add(0x40, mul(67, 32)))
            let path := add(base, add(64, mul(67, 32)))
            let idx := page
            for { let h := 0 } lt(h, 10) { h := add(h, 1) } {
                let sib := calldataload(add(path, mul(h, 32)))
                let parent := shr(1, idx)
                mstore(add(m, 0x20), or(or(shl(248, 3), shl(32, add(h, 1))), parent))
                switch and(idx, 1)
                case 0 {
                    mstore(add(m, 0x40), node)
                    mstore(add(m, 0x60), sib)
                }
                default {
                    mstore(add(m, 0x40), sib)
                    mstore(add(m, 0x60), node)
                }
                node := keccak256(m, 0x80)
                idx := parent
            }
            mstore(add(m, 0x20), shl(248, 4))
            mstore(add(m, 0x40), node)
            ok := eq(keccak256(m, 0x60), key)
        }
    }
}
