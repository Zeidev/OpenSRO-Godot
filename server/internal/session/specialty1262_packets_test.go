package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TheOpenSRO/OpenSRO/server/internal/account"
	"github.com/TheOpenSRO/OpenSRO/server/internal/character"
	"github.com/TheOpenSRO/OpenSRO/server/internal/cos"
	"github.com/TheOpenSRO/OpenSRO/server/internal/equipment"
	"github.com/TheOpenSRO/OpenSRO/server/internal/gateway"
	"github.com/TheOpenSRO/OpenSRO/server/internal/inventory"
	"github.com/TheOpenSRO/OpenSRO/server/internal/jobs"
	"github.com/TheOpenSRO/OpenSRO/server/internal/leveldata"
	"github.com/TheOpenSRO/OpenSRO/server/internal/npcspawn"
	"github.com/TheOpenSRO/OpenSRO/server/internal/npctalk"
	"github.com/TheOpenSRO/OpenSRO/server/internal/proto"
	"github.com/TheOpenSRO/OpenSRO/server/internal/refdata"
	"github.com/TheOpenSRO/OpenSRO/server/internal/specialty"
	"github.com/TheOpenSRO/OpenSRO/server/internal/species"
	"github.com/TheOpenSRO/OpenSRO/server/internal/timedjob"
	"github.com/TheOpenSRO/OpenSRO/server/internal/trade"
	"github.com/TheOpenSRO/OpenSRO/server/internal/world"
)

func TestSpecialTradeTimedJobPackets1262(t *testing.T) {
	ctx := context.Background()
	items := refdata.NewMemStore()
	if err := items.ImportItems(ctx, []refdata.Item{
		{ID: fxGood, CodeName: "ITEM_ETC_TRADE_CH_01", MaxStack: 5000, TypeID1: 3, TypeID2: 3, TypeID3: 8, TypeID4: 2,
			Price: 4000, SellPrice: 4000, CanSell: true, CanPick: true},
	}); err != nil {
		t.Fatal(err)
	}
	cols := make([]string, len(species.CSVColumns))
	for i, c := range species.CSVColumns {
		switch c {
		case "ID":
			cols[i] = "1906"
		case "CodeName":
			cols[i] = "COS_T_DONKEY"
		case "TypeID4":
			cols[i] = "2"
		case "Rarity", "InventorySize":
			cols[i] = "1"
		case "Level":
			cols[i] = "20"
		case "MaxHP":
			cols[i] = "3933"
		case "WalkSpeed":
			cols[i] = "19"
		case "RunSpeed":
			cols[i] = "36"
		case "Model", "OrgCodeName", "NameKey", "Name", "DescStrID":
			cols[i] = ""
		default:
			cols[i] = "0"
		}
	}
	table, err := species.Read(strings.NewReader(strings.Join(species.CSVColumns, ",") + "\n" + strings.Join(cols, ",") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	lt, err := leveldata.ParseCSV(strings.NewReader("level,exp\n30,100,1,1,15000000,15000000,15000000,1000\n"))
	if err != nil {
		t.Fatal(err)
	}
	old := levelTable
	SetLevelTable(lt)
	t.Cleanup(func() { SetLevelTable(old) })

	chars := character.NewMemStore()
	accounts := account.NewMemStore()
	if _, err := accounts.Register(ctx, "trader", "pw"); err != nil {
		t.Fatal(err)
	}
	acct, _ := accounts.Authenticate(ctx, "trader", "pw")
	c0, err := chars.Create(ctx, acct.ID, "Tess")
	if err != nil {
		t.Fatal(err)
	}
	cid := c0.ID
	if err := chars.SetLeveling(ctx, cid, 30, 0, 0, 20, 20); err != nil {
		t.Fatal(err)
	}
	_ = chars.AddGold(ctx, cid, 1000000)
	start, _ := chars.GetByID(ctx, cid)
	hub := world.NewHub()
	store := cos.NewMemStore()
	bags := inventory.NewMemStore(items)
	bags.SetCapacityFunc(func(ctx context.Context, id int64) int {
		r, err := store.Get(ctx, id)
		if err != nil {
			return 0
		}
		return r.InvSize
	})
	inv := inventory.NewMemStore(items)
	SetCOSDeps(store, bags, table, nil, inv, items, chars, hub, nil, nil)
	t.Cleanup(func() { SetCOSDeps(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil) })
	js := jobs.NewMemStore()
	SetJobDeps(JobDeps{Store: js, Chars: chars, Hub: hub})
	t.Cleanup(func() { jobRT.Store(nil) })
	_ = js.Save(ctx, jobs.Record{CharID: cid, Kind: jobs.KindTrader, Level: 1})
	if err := js.SetAlias(ctx, cid, "Merchy"); err != nil {
		t.Fatal(err)
	}
	jobStates.Store(cid, byte(jobs.KindTrader))
	t.Cleanup(func() { jobStates.Delete(cid); jobRecs.Delete(cid); forgetTradeScale(cid) })

	buyer := npcAt(7, 100, 0, npcspawn.FromNest)
	buyer.Code, buyer.RefID, buyer.Shop = "NPC_CH_SPECIAL", 2010, true
	buyer.Flags, buyer.Interact = npcspawn.FlagInteractions, []byte{1, 0x0c}
	installNPCsForTest(t, buyer)
	rows, _ := specialty.ReadQuotes(strings.NewReader("1,1,2010," + strconv.FormatInt(fxGood, 10) + ",1.1,1.1,1.1,50000,250,50000\n"))
	tstore := timedjob.NewMemStore()
	SetSpecialtyDeps(SpecialtyDeps{
		Board:        specialty.NewBoard(rows, func(int64) int64 { return 4000 }),
		Shops:        specialty.Shops{"NPC_CH_SPECIAL": {{NPC: "NPC_CH_SPECIAL", Item: fxGood, Specialty: true}}},
		SpecialGoods: true, Timed: tstore, Items: items, Chars: chars,
	})
	t.Cleanup(func() { specialtyRT.Store(nil) })

	eq := equipment.NewMemStore(inventory.NewMemStore(nil))
	trades := trade.NewHub()
	handle := gateway.Chain(LoginHandler(accounts), WorldHandler(chars, eq, hub), NPCTalkHandler(hub, trades),
		ItemOpHandler(ItemOpDeps{Hub: hub, Inv: inv, Items: items, Chars: chars, Trades: trades}), TradeInfoHandler())
	srv := &gateway.Server{Addr: freeAddr(t), Handle: handle}
	sctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	serveForTest(t, sctx, srv)
	conn := dialTestServer(t, srv.Addr)
	t.Cleanup(func() { conn.Close() })
	c := &chatClient{t: t, conn: conn, r: bufio.NewReader(conn)}
	c.send(OpLogin, (&LoginRequest{Username: "trader", Password: "pw"}).Encode())
	if lr, err := DecodeLoginResult(c.next(OpLoginResult).Data); err != nil || !lr.OK {
		t.Fatalf("login: %v %+v", err, lr)
	}
	c.send(OpEnterWorld, (&EnterWorldRequest{CharacterName: "Tess"}).Encode())
	if er, err := DecodeEnterWorldResult(c.next(OpEnterWorldResult).Data); err != nil || !er.OK {
		t.Fatalf("enter: %v %+v", err, er)
	}
	e, ok := hub.FindByName("Tess")
	if !ok {
		t.Fatal("not in the world")
	}
	if e.Zone != "jangan" {
		t.Skipf("the test NPC stands in the jangan frame; the world put Tess in %q", e.Zone)
	}
	hub.Relocate(e.Session, world.Position{X: 110, Z: 0}, world.MoveRelocate, 0)
	e, _ = hub.FindByName("Tess")

	row, _ := cosRowByCode("COS_T_DONKEY")
	rec := cos.Record{OwnerCharID: cid, RefCharID: row.ID, HP: row.MaxHP, Level: row.Level,
		State: cos.StateAlive | cos.StateSummoned}
	id, err := store.Create(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	rec.ID = id
	o := spawnCOS(e, rec, row, 0, -1, cosSpawnTypeSummoned, time.Now())
	c.next(cos.OpCOSData)

	buy := func(count uint16) {
		b := []byte{ItemMoveBuyToCOS, 0, 0, 0, 0, 0, 0}
		b = binary.LittleEndian.AppendUint16(b, count)
		b = binary.LittleEndian.AppendUint32(b, buyer.UID)
		c.send(OpItemMove, b)
	}
	expectBuy := func(what string) {
		t.Helper()
		got := c.next(OpItemMoveResult).Data
		want := []byte{1, ItemMoveBuyToCOS}
		want = binary.LittleEndian.AppendUint32(want, o.uid)
		want = append(want, 0, 0, 1, 0, 1, 0)
		if !bytes.Equal(got, want) {
			t.Fatalf("%s: % x, want % x", what, got, want)
		}
	}
	// The store stays open: two purchases pass, the first writes job 7 / 0.
	c.send(npctalk.OpSelect, npctalk.EncodeEntity(buyer.UID))
	c.next(npctalk.OpSelectResult)
	c.send(npctalk.OpOpen, append(npctalk.EncodeEntity(buyer.UID), 0x0c))
	c.next(npctalk.OpOpenResult)
	buy(1)
	expectBuy("first bargain buy")
	// The conversation's end: 0x320C {7, 600}, then the ban.
	c.send(npctalk.OpEnd, npctalk.EncodeEntity(buyer.UID))
	c.next(npctalk.OpEndResult)
	c.next(OpSafeTrade)
	if got := c.next(proto.OpTimedJobPush).Data; !bytes.Equal(got, []byte{7, 0x58, 0x02, 0, 0}) {
		t.Fatalf("0x320C: % x", got)
	}
	buy(1)
	if got := c.next(OpItemMoveResult).Data; !bytes.Equal(got, EncodeItemFail(tradeErrTimedJob)) {
		t.Fatalf("after the end: % x, want 0x18d1", got)
	}
	// The same through the store's reopening: clear the ban, buy again, open.
	if err := tstore.Delete(ctx, cid, 7, "", 1); err != nil {
		t.Fatal(err)
	}
	if err := bags.RemoveItem(ctx, id, 0, 1); err != nil {
		t.Fatal(err)
	}
	buy(1)
	expectBuy("buy after the ban")
	c.send(npctalk.OpSelect, npctalk.EncodeEntity(buyer.UID))
	c.next(npctalk.OpSelectResult)
	c.send(npctalk.OpOpen, append(npctalk.EncodeEntity(buyer.UID), 0x0c))
	c.next(npctalk.OpOpenResult)
	if got := c.next(proto.OpTimedJobPush).Data; !bytes.Equal(got, []byte{7, 0x58, 0x02, 0, 0}) {
		t.Fatalf("0x320C on opening: % x", got)
	}
	c.next(OpTradePrices)
	buy(1)
	if got := c.next(OpItemMoveResult).Data; !bytes.Equal(got, EncodeItemFail(tradeErrTimedJob)) {
		t.Fatalf("after the reopening: % x, want 0x18d1", got)
	}
	_ = start.Gold
}
