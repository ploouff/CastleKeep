//go:build !js

package main

// Dollars on Solana: the tests for dollars on Ethereum, on Solana instead.
// (On a chain that acts like the public one: TestSolanaPublic.)

import (
	"testing"

	"castlekeep-console/basics"
)

func TestDollarVaultSolana(t *testing.T)             { onSolana(t); TestDollarVault(t) }
func TestDollarsLeaveAloneSolana(t *testing.T)       { onSolana(t); TestDollarsLeaveAlone(t) }
func TestDollarsSavedSolana(t *testing.T)            { onSolana(t); TestDollarsSaved(t) }
func TestDollarsInterruptedSolana(t *testing.T)      { onSolana(t); TestDollarsInterrupted(t) }
func TestDollarsTowerSolana(t *testing.T)            { onSolana(t); TestDollarsTower(t) }
func TestDollarsSharedSolana(t *testing.T)           { onSolana(t); TestDollarsShared(t) }
func TestDollarsOldCopySolana(t *testing.T)          { onSolana(t); TestDollarsOldCopy(t) }
func TestDollarsReservesSolana(t *testing.T)         { onSolana(t); TestDollarsReserves(t) }
func TestDollarsTwoExchangesSolana(t *testing.T)     { onSolana(t); TestDollarsTwoExchanges(t) }
func TestDollarOrdersSolana(t *testing.T)            { onSolana(t); TestDollarOrders(t) }
func TestDollarOrdersInterruptedSolana(t *testing.T) { onSolana(t); TestDollarOrdersInterrupted(t) }
func TestAttackDollarFillSolana(t *testing.T)        { onSolana(t); TestAttackDollarFill(t) }
func TestSendDollarsSolana(t *testing.T)             { onSolana(t); TestSendDollars(t) }
func TestFeeDollarsSolana(t *testing.T)              { onSolana(t); TestFeeDollars(t) }
func TestFirstCoinsDollarsSolana(t *testing.T)       { onSolana(t); TestFirstCoinsDollars(t) }

func TestDollarsTwoNetworksSolana(t *testing.T) { dollarsTwoNetworks(t, basics.SolID) }
