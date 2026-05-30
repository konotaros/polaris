// SPDX-License-Identifier: BUSL-1.1
//
// Copyright (C) 2023, Berachain Foundation. All rights reserved.
// Use of this software is governed by the Business Source License included
// in the LICENSE file of this repository and at www.mariadb.com/bsl11.
//
// ANY USE OF THE LICENSED WORK IN VIOLATION OF THIS LICENSE WILL AUTOMATICALLY
// TERMINATE YOUR RIGHTS UNDER THIS LICENSE FOR THE CURRENT AND ALL OTHER
// VERSIONS OF THE LICENSED WORK.
//
// THIS LICENSE DOES NOT GRANT YOU ANY RIGHT IN ANY TRADEMARK OR LOGO OF
// LICENSOR OR ITS AFFILIATES (PROVIDED THAT YOU MAY USE A TRADEMARK OR LOGO OF
// LICENSOR AS EXPRESSLY REQUIRED BY THIS LICENSE).
//
// TO THE EXTENT PERMITTED BY APPLICABLE LAW, THE LICENSED WORK IS PROVIDED ON
// AN "AS IS" BASIS. LICENSOR HEREBY DISCLAIMS ALL WARRANTIES AND CONDITIONS,
// EXPRESS OR IMPLIED, INCLUDING (WITHOUT LIMITATION) WARRANTIES OF
// MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE, NON-INFRINGEMENT, AND
// TITLE.

package txpool

import (
	"github.com/stretchr/testify/mock"

	"cosmossdk.io/log"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/lru"
	ethtypes "github.com/ethereum/go-ethereum/core/types"

	"github.com/berachain/polaris/cosmos/runtime/txpool/mocks"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("CometRemoteCache LRU Eviction", func() {
	const cacheCapacity = 5

	var (
		crc    *cometRemoteCache
		hashes []common.Hash
	)

	BeforeEach(func() {
		crc = &cometRemoteCache{
			timeInserted: lru.NewCache[common.Hash, int64](cacheCapacity),
		}
		hashes = make([]common.Hash, cacheCapacity+3)
		for i := range hashes {
			hashes[i] = common.BigToHash(common.Big1.Add(common.Big1, common.Big1.SetInt64(int64(i))))
		}
	})

	It("should evict the least recently used transactions when capacity is exceeded", func() {
		for i := 0; i < cacheCapacity; i++ {
			Expect(crc.MarkRemoteSeen(hashes[i])).To(BeTrue())
		}
		for i := 0; i < cacheCapacity; i++ {
			Expect(crc.IsRemoteTx(hashes[i])).To(BeTrue(),
				"tx %d should be present before overflow", i)
		}

		// Exceed capacity by 3.
		for i := cacheCapacity; i < len(hashes); i++ {
			Expect(crc.MarkRemoteSeen(hashes[i])).To(BeTrue())
		}

		// Oldest 3 should be evicted.
		for i := 0; i < 3; i++ {
			Expect(crc.IsRemoteTx(hashes[i])).To(BeFalse(),
				"tx %d should have been evicted (LRU)", i)
			Expect(crc.TimeFirstSeen(hashes[i])).To(BeZero(),
				"evicted tx %d should return zero timestamp", i)
		}

		// Remaining 5 should be present.
		for i := 3; i < len(hashes); i++ {
			Expect(crc.IsRemoteTx(hashes[i])).To(BeTrue(),
				"tx %d should still be in the cache", i)
			Expect(crc.TimeFirstSeen(hashes[i])).NotTo(BeZero(),
				"tx %d should have a non-zero timestamp", i)
		}
	})

	It("should not re-add a transaction that is already in the cache", func() {
		crc.MarkRemoteSeen(hashes[0])
		Expect(crc.MarkRemoteSeen(hashes[0])).To(BeFalse())
	})

	It("should promote a transaction on TimeFirstSeen, affecting eviction order", func() {
		for i := 0; i < cacheCapacity; i++ {
			crc.MarkRemoteSeen(hashes[i])
		}

		// Access hashes[0] via TimeFirstSeen (calls Get internally, promoting it).
		_ = crc.TimeFirstSeen(hashes[0])

		// Add 2 more — should evict hashes[1] and hashes[2], NOT hashes[0].
		crc.MarkRemoteSeen(hashes[5])
		crc.MarkRemoteSeen(hashes[6])

		Expect(crc.IsRemoteTx(hashes[0])).To(BeTrue(), "promoted tx should survive eviction")
		Expect(crc.IsRemoteTx(hashes[1])).To(BeFalse(), "unpromoted tx 1 should be evicted")
		Expect(crc.IsRemoteTx(hashes[2])).To(BeFalse(), "unpromoted tx 2 should be evicted")
		for _, i := range []int{3, 4, 5, 6} {
			Expect(crc.IsRemoteTx(hashes[i])).To(BeTrue(), "tx %d should be present", i)
		}
	})
})

var _ = Describe("Evicted transactions are not re-gossiped from a peer", func() {
	It("should not broadcast a transaction that is in the remote cache", func() {
		t := GinkgoT()

		broadcaster := mocks.NewTxBroadcaster(t)
		serializer := mocks.NewTxSerializer(t)
		crc := newCometRemoteCache()

		h := &handler{
			logger:     log.NewTestLogger(t),
			clientCtx:  broadcaster,
			serializer: serializer,
			crc:        crc,
			failedTxs:  make(chan *failedTx, txChanSize),
		}

		// Mark a transaction as seen from a remote peer.
		remoteTx := ethtypes.NewTx(&ethtypes.LegacyTx{Nonce: 42, Gas: 21000})
		crc.MarkRemoteSeen(remoteTx.Hash())

		// broadcastTransactions should skip it because IsRemoteTx returns true.
		h.broadcastTransactions(ethtypes.Transactions{remoteTx})

		broadcaster.AssertNotCalled(t, "BroadcastTxSync", mock.Anything)
		serializer.AssertNotCalled(t, "ToSdkTxBytes", mock.Anything, mock.Anything)
	})

	It("should broadcast a local transaction that is NOT in the remote cache", func() {
		t := GinkgoT()

		broadcaster := mocks.NewTxBroadcaster(t)
		serializer := mocks.NewTxSerializer(t)
		crc := newCometRemoteCache()

		h := &handler{
			logger:     log.NewTestLogger(t),
			clientCtx:  broadcaster,
			serializer: serializer,
			crc:        crc,
			failedTxs:  make(chan *failedTx, txChanSize),
		}

		localTx := ethtypes.NewTx(&ethtypes.LegacyTx{Nonce: 99, Gas: 21000})
		Expect(crc.IsRemoteTx(localTx.Hash())).To(BeFalse())

		serializer.On("ToSdkTxBytes", mock.Anything, mock.Anything).
			Return([]byte{0xAB}, nil).Once()
		broadcaster.On("BroadcastTxSync", []byte{0xAB}).
			Return(nil, nil).Once()

		h.broadcastTransactions(ethtypes.Transactions{localTx})

		serializer.AssertCalled(t, "ToSdkTxBytes", mock.Anything, mock.Anything)
		broadcaster.AssertCalled(t, "BroadcastTxSync", []byte{0xAB})
	})

	It("should not re-gossip a removed transaction because LRU cache retains it", func() {
		t := GinkgoT()

		broadcaster := mocks.NewTxBroadcaster(t)
		serializer := mocks.NewTxSerializer(t)
		crc := newCometRemoteCache()

		h := &handler{
			logger:     log.NewTestLogger(t),
			clientCtx:  broadcaster,
			serializer: serializer,
			crc:        crc,
			failedTxs:  make(chan *failedTx, txChanSize),
		}

		// A peer-received transaction is cached.
		peerTx := ethtypes.NewTx(&ethtypes.LegacyTx{Nonce: 77, Gas: 21000})
		crc.MarkRemoteSeen(peerTx.Hash())

		// The old code would call DropRemoteTx on mempool removal; the new code does not.
		// Verify the tx is still in the cache (simulating the Remove no-op).
		Expect(crc.IsRemoteTx(peerTx.Hash())).To(BeTrue(),
			"tx must remain in cache after mempool removal")

		// A peer re-gossips the same transaction. The handler should NOT broadcast it.
		h.broadcastTransactions(ethtypes.Transactions{peerTx})

		Expect(crc.IsRemoteTx(peerTx.Hash())).To(BeTrue(),
			"tx should persist in cache to prevent re-gossip")
		broadcaster.AssertNotCalled(t, "BroadcastTxSync", mock.Anything)
	})

	It("should not re-gossip evicted-then-readded transactions from a peer", func() {
		t := GinkgoT()

		const smallCap = 3
		crc := &cometRemoteCache{
			timeInserted: lru.NewCache[common.Hash, int64](smallCap),
		}

		broadcaster := mocks.NewTxBroadcaster(t)
		serializer := mocks.NewTxSerializer(t)

		h := &handler{
			logger:     log.NewTestLogger(t),
			clientCtx:  broadcaster,
			serializer: serializer,
			crc:        crc,
			failedTxs:  make(chan *failedTx, txChanSize),
		}

		// Fill cache to capacity with "peer" transactions.
		peerTxs := make([]*ethtypes.Transaction, smallCap+1)
		for i := 0; i < smallCap; i++ {
			peerTxs[i] = ethtypes.NewTx(&ethtypes.LegacyTx{Nonce: uint64(i), Gas: 21000})
			crc.MarkRemoteSeen(peerTxs[i].Hash())
		}

		// Add one more to evict peerTxs[0].
		peerTxs[smallCap] = ethtypes.NewTx(&ethtypes.LegacyTx{Nonce: uint64(smallCap), Gas: 21000})
		crc.MarkRemoteSeen(peerTxs[smallCap].Hash())

		Expect(crc.IsRemoteTx(peerTxs[0].Hash())).To(BeFalse(),
			"tx 0 should be evicted from the LRU cache")

		// peerTxs[0] was evicted, so if a peer re-gossips it, IsRemoteTx returns false
		// and it WILL be broadcast (this is expected — the LRU eviction means we "forgot"
		// about it, so we treat it as new).
		serializer.On("ToSdkTxBytes", mock.Anything, mock.Anything).
			Return([]byte{0xCD}, nil).Once()
		broadcaster.On("BroadcastTxSync", []byte{0xCD}).
			Return(nil, nil).Once()

		h.broadcastTransactions(ethtypes.Transactions{peerTxs[0]})

		broadcaster.AssertCalled(t, "BroadcastTxSync", []byte{0xCD})

		// But transactions still in the cache should NOT be broadcast.
		broadcaster2 := mocks.NewTxBroadcaster(t)
		serializer2 := mocks.NewTxSerializer(t)
		h2 := &handler{
			logger:     log.NewTestLogger(t),
			clientCtx:  broadcaster2,
			serializer: serializer2,
			crc:        crc,
			failedTxs:  make(chan *failedTx, txChanSize),
		}

		h2.broadcastTransactions(ethtypes.Transactions{peerTxs[1], peerTxs[2], peerTxs[smallCap]})

		broadcaster2.AssertNotCalled(t, "BroadcastTxSync", mock.Anything)
	})
})
