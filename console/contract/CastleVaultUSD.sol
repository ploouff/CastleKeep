// SPDX-License-Identifier: MIT
pragma solidity ^0.8.24;

/// @title TestDollar
/// @notice A made-up dollar for trying Castlekeep on test networks. Anyone can
/// make as many as they like, so it's worth nothing. It works like the usual
/// dollar tokens: 18 decimals, transfers, allowances, and allowances given by
/// a signature (EIP-2612 "permit"), so opening a vault is one transaction.
///
/// TEST NETWORKS ONLY. Not audited.
contract TestDollar {
    string public constant name = "Castlekeep Test Dollar";
    string public constant symbol = "tUSD";
    uint8 public constant decimals = 18;
    uint256 public constant MOST = 1e9 * 1e18; // made at once, so the total can't run over

    uint256 public totalSupply;
    mapping(address => uint256) public balanceOf;
    mapping(address => mapping(address => uint256)) public allowance;
    mapping(address => uint256) public nonces;

    bytes32 private constant PERMIT =
        keccak256("Permit(address owner,address spender,uint256 value,uint256 nonce,uint256 deadline)");

    event Transfer(address indexed from, address indexed to, uint256 value);
    event Approval(address indexed owner, address indexed spender, uint256 value);

    function mint(address to, uint256 amount) external {
        require(to != address(0), "bad address");
        require(amount <= MOST, "too much at once");
        totalSupply += amount;
        balanceOf[to] += amount;
        emit Transfer(address(0), to, amount);
    }

    function transfer(address to, uint256 amount) external returns (bool) {
        _move(msg.sender, to, amount);
        return true;
    }

    function approve(address spender, uint256 amount) external returns (bool) {
        allowance[msg.sender][spender] = amount;
        emit Approval(msg.sender, spender, amount);
        return true;
    }

    function transferFrom(address from, address to, uint256 amount) external returns (bool) {
        uint256 may = allowance[from][msg.sender];
        require(may >= amount, "allowance too small");
        if (may != type(uint256).max) {
            allowance[from][msg.sender] = may - amount;
        }
        _move(from, to, amount);
        return true;
    }

    function DOMAIN_SEPARATOR() public view returns (bytes32) {
        return keccak256(
            abi.encode(
                keccak256("EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"),
                keccak256(bytes(name)),
                keccak256("1"),
                block.chainid,
                address(this)
            )
        );
    }

    function permit(address owner, address spender, uint256 value, uint256 deadline, uint8 v, bytes32 r, bytes32 s)
        external
    {
        require(block.timestamp <= deadline, "permit is too old");
        bytes32 what = keccak256(abi.encode(PERMIT, owner, spender, value, nonces[owner]++, deadline));
        address by = ecrecover(keccak256(abi.encodePacked("\x19\x01", DOMAIN_SEPARATOR(), what)), v, r, s);
        require(by != address(0) && by == owner, "bad permit signature");
        allowance[owner][spender] = value;
        emit Approval(owner, spender, value);
    }

    function _move(address from, address to, uint256 amount) private {
        require(to != address(0), "bad address");
        uint256 has = balanceOf[from];
        require(has >= amount, "not enough dollars");
        balanceOf[from] = has - amount;
        balanceOf[to] += amount;
        emit Transfer(from, to, amount);
    }
}

/// @title CastleVaultUSD
/// @notice Castlekeep's vault for dollars. The rules, the states and the
/// messages both sides sign are CastleVault's; only the money is a token
/// instead of ETH. The user may open a vault with nothing in it, since the
/// dollars can come from the exchange's side when the user buys them there.
///
/// TEST NETWORKS ONLY. Not audited.
contract CastleVaultUSD {
    struct Sig {
        uint8 v;
        bytes32 r;
        bytes32 s;
    }

    struct Vault {
        address user;
        address exchange;
        uint256 amount; // dollars locked in total (18 decimals)
        uint256 userDeposit; // what the user put in
        uint256 exchangeDeposit; // what the exchange put in
        uint64 exitDelay; // seconds
        uint64 exitStart; // 0 = no exit requested
        uint64 bestNonce; // highest nonce submitted during the exit window
        uint256 bestUser; // user's share in that state
        bool hasBest;
        bool closed;
    }

    TestDollar public token;
    mapping(uint256 => Vault) public vaults;
    uint256 public nextId;

    event Opened(uint256 indexed id, address user, address exchange, uint256 amount, uint64 exitDelay);
    event Funded(uint256 indexed id, uint256 exchangeAmount);
    event Settled(uint256 indexed id, uint64 nonce, uint256 userAmount, uint256 exchangeAmount);
    event ExitRequested(uint256 indexed id, address by, uint64 deadline);
    event StateSubmitted(uint256 indexed id, address by, uint64 nonce, uint256 userAmount);
    event Finalized(uint256 indexed id, uint256 userAmount, uint256 exchangeAmount);

    constructor() {
        token = new TestDollar();
    }

    /// Opens a vault with `amount` of the caller's dollars (0 is fine). The
    /// permit lets this contract take them; it isn't looked at if it may
    /// already (someone else can have handed the same permit in first).
    function open(address exchange, uint64 exitDelay, uint256 amount, uint256 deadline, Sig calldata permit)
        external
        returns (uint256 id)
    {
        require(exchange != address(0) && exchange != msg.sender, "bad exchange address");
        require(exitDelay >= 60, "exit delay too short");
        id = nextId++;
        vaults[id] = Vault(msg.sender, exchange, amount, amount, 0, exitDelay, 0, 0, 0, false, false);
        if (amount > 0) {
            if (token.allowance(msg.sender, address(this)) < amount) {
                token.permit(msg.sender, address(this), amount, deadline, permit.v, permit.r, permit.s);
            }
            require(token.transferFrom(msg.sender, address(this), amount), "couldn't take the dollars");
        }
        emit Opened(id, msg.sender, exchange, amount, exitDelay);
    }

    /// The exchange locks its own dollars so the user can buy them. It can add
    /// more later (each deposit adds to the exchange's side).
    function fund(uint256 id, uint256 amount) external {
        Vault storage v = vaults[id];
        require(msg.sender == v.exchange, "only the exchange can add buying capacity");
        require(amount > 0, "nothing locked");
        require(!v.closed, "vault is closed");
        require(v.exitStart == 0, "an exit is in progress");
        v.exchangeDeposit += amount;
        v.amount += amount;
        require(token.transferFrom(msg.sender, address(this), amount), "couldn't take the dollars");
        emit Funded(id, amount);
    }

    /// The message both parties sign for a state.
    function stateHash(uint256 id, uint64 nonce, uint256 userAmount) public view returns (bytes32) {
        return keccak256(abi.encodePacked("castlekeep-state", block.chainid, address(this), id, nonce, userAmount));
    }

    /// The message both parties sign to settle. It is separate from stateHash, so a
    /// signature on an old trade state can't be used to close the vault early.
    function settleHash(uint256 id, uint64 nonce, uint256 userAmount) public view returns (bytes32) {
        return keccak256(abi.encodePacked("castlekeep-settle", block.chainid, address(this), id, nonce, userAmount));
    }

    function _check(Vault storage v, bytes32 message, uint256 userAmount, Sig calldata us, Sig calldata es)
        internal
        view
    {
        require(userAmount <= v.amount, "split is larger than the vault");
        bytes32 h = keccak256(abi.encodePacked("\x19Ethereum Signed Message:\n32", message));
        require(ecrecover(h, us.v, us.r, us.s) == v.user, "missing a valid user signature");
        require(ecrecover(h, es.v, es.r, es.s) == v.exchange, "missing a valid exchange signature");
    }

    /// Cooperative close: both signed the settle message for this split, pay it out now.
    function settle(uint256 id, uint64 nonce, uint256 userAmount, Sig calldata us, Sig calldata es) external {
        Vault storage v = vaults[id];
        require(v.user != address(0), "no such vault");
        require(!v.closed, "vault is closed");
        require(v.exitStart == 0, "an exit is in progress; submit a state instead");
        _check(v, settleHash(id, nonce, userAmount), userAmount, us, es);
        emit Settled(id, nonce, userAmount, v.amount - userAmount);
        _payout(v, userAmount);
    }

    /// Either party can start the exit window.
    function requestExit(uint256 id) external {
        Vault storage v = vaults[id];
        require(msg.sender == v.user || msg.sender == v.exchange, "only the user or exchange can do this");
        require(!v.closed, "vault is closed");
        require(v.exitStart == 0, "an exit was already requested");
        v.exitStart = uint64(block.timestamp);
        emit ExitRequested(id, msg.sender, v.exitStart + v.exitDelay);
    }

    /// During the window, submit a signed state. Only newer states replace older ones.
    function submitState(uint256 id, uint64 nonce, uint256 userAmount, Sig calldata us, Sig calldata es) external {
        Vault storage v = vaults[id];
        require(!v.closed, "vault is closed");
        require(v.exitStart != 0, "no exit has been requested");
        require(block.timestamp < uint256(v.exitStart) + v.exitDelay, "the exit window has ended");
        require(!v.hasBest || nonce > v.bestNonce, "a newer state was already submitted");
        _check(v, stateHash(id, nonce, userAmount), userAmount, us, es);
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
        _payout(v, userAmount);
    }

    function _payout(Vault storage v, uint256 userAmount) internal {
        v.closed = true;
        uint256 exchangeAmount = v.amount - userAmount;
        if (userAmount > 0) {
            require(token.transfer(v.user, userAmount), "payment to user failed");
        }
        if (exchangeAmount > 0) {
            require(token.transfer(v.exchange, exchangeAmount), "payment to exchange failed");
        }
    }
}
