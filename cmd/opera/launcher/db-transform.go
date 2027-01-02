package launcher

import (
	"bytes"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/batched"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/table"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/log"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"gopkg.in/urfave/cli.v1"

	"github.com/Fantom-foundation/go-opera/integration"
	"github.com/Fantom-foundation/go-opera/utils/compactdb"
)

// checkCache is for opening the databases only to check them.
var checkCache = integration.DBsCacheConfig{Table: map[string]integration.DBCacheConfig{"": {Cache: 16 * opt.MiB, Fdlimit: 64}}}

func dbTransform(ctx *cli.Context) error {
	return transformDBs(makeAllConfigs(ctx))
}

func transformDBs(cfg *config) (err error) {
	chaindataDir, err := filepath.Abs(filepath.Join(cfg.Node.DataDir, "chaindata"))
	if err != nil {
		return err
	}
	unlock, err := integration.LockChaindata(chaindataDir)
	if err != nil {
		return err
	}
	defer unlock()

	if pending, err := integration.TransformPending(chaindataDir); err != nil {
		return err
	} else if pending {
		// The saved plan is authoritative. A retry without the original
		// --db.preset must not start a second conversion to the default.
		return finishTransform(chaindataDir)
	}
	if err := checkOldTransformDir(cfg.Node.DataDir); err != nil {
		return err
	}
	if err := removeTransformDir(chaindataDir); err != nil {
		return err
	}
	integration.MakeDBDirs(chaindataDir)
	// get supported DB producers
	dbTypes := makeUncheckedCachedDBsProducers(chaindataDir)
	types := make([]multidb.TypeName, 0, len(dbTypes))
	for typ := range dbTypes {
		types = append(types, typ)
	}
	if err := checkLinks(chaindataDir, types); err != nil {
		return err
	}
	flushID, err := integration.ReadFlushID(chaindataDir, checkCache)
	if err != nil {
		return fmt.Errorf("the databases can't be transformed. Stop other processes using them and "+
			"check the database error before retrying: %w", err)
	}

	byReq, err := readRoutes(cfg, dbTypes)
	if err != nil {
		return fmt.Errorf("failed to read routes: %w", err)
	}
	byDB := separateIntoDBs(byReq)

	// weed out DBs which don't need transformation
	{
		for _, byReqOfDB := range byDB {
			match := true
			for _, e := range byReqOfDB {
				if e.Old != e.New {
					match = false
					break
				}
			}
			if match {
				for _, e := range byReqOfDB {
					delete(byReq, e.Req)
				}
			}
		}
	}
	if len(byReq) == 0 {
		log.Info("No DB transformation is needed")
		return nil
	}

	// check if new layout is contradictory
	for _, e0 := range byReq {
		for _, e1 := range byReq {
			if e0 == e1 {
				continue
			}
			if dbLocatorOf(e0.New) == dbLocatorOf(e1.New) && strings.HasPrefix(e0.New.Table, e1.New.Table) {
				return fmt.Errorf("the new DB layout is contradictory: %s/%s has the table %q for %s and %q for %s",
					e0.New.Type, e0.New.Name, e0.New.Table, e0.Req, e1.New.Table, e1.Req)
			}
		}
	}

	// Capture the intended table lists before grouping consumes byReq.
	plan := transformPlan{Tables: make(map[string]multidb.Route, len(byReq))}
	for req, entry := range byReq {
		plan.Tables[req] = entry.New
	}
	// separate entries into inter-linked components
	byComponents := make([]map[string]dbMigrationEntry, 0)
	for componentI := 0; len(byReq) > 0; componentI++ {
		var someEntry dbMigrationEntry
		for _, e := range byReq {
			someEntry = e
			break
		}

		// DFS
		component := make(map[string]dbMigrationEntry)
		stack := make(dbMigrationEntries, 0)
		for pwalk := &someEntry; pwalk != nil; pwalk = stack.Pop() {
			if _, ok := component[pwalk.Req]; ok {
				continue
			}
			component[pwalk.Req] = *pwalk
			delete(byReq, pwalk.Req)
			for _, e := range byDB[dbLocatorOf(pwalk.Old)] {
				stack = append(stack, e)
			}
			for _, e := range byDB[dbLocatorOf(pwalk.New)] {
				stack = append(stack, e)
			}
		}
		byComponents = append(byComponents, component)
	}

	// find all problems that don't need the copies
	byComponents = slices.DeleteFunc(byComponents, func(component map[string]dbMigrationEntry) bool {
		rename, ok := onlyRename(dbTypes, component)
		if ok {
			plan.Renames = append(plan.Renames, rename)
		}
		return ok
	})
	originals, targets := make(map[multidb.DBLocator]bool), make(map[multidb.DBLocator]bool)
	for _, component := range byComponents {
		for _, e := range component {
			originals[dbLocatorOf(e.Old)] = true
			targets[dbLocatorOf(e.New)] = true
		}
	}
	plan.Originals, plan.Copies = sortedDBs(originals), sortedDBs(targets)
	moved := append(slices.Clone(plan.Originals), plan.Copies...)
	for _, rename := range plan.Renames {
		moved = append(moved, rename.Old, rename.New)
		targets[rename.New] = true
	}
	for db := range targets {
		if found, err := exists(dbPath(chaindataDir, db)); err != nil {
			return err
		} else if found && !originals[db] {
			return fmt.Errorf("%s exists already, but isn't one of the databases to transform", dbPath(chaindataDir, db))
		}
	}
	if err := checkSpace(chaindataDir, plan.Originals); err != nil {
		return err
	}
	integration.MakeDBDirs(copiesDir(chaindataDir))
	preparing := true
	defer func() {
		if preparing && integration.CheckTransformFinished(chaindataDir) == nil {
			err = errors.Join(err, removeTransformDir(chaindataDir))
		}
	}()
	if err := checkMovable(chaindataDir, moved); err != nil {
		return err
	}

	tmpDbTypes := makeUncheckedCachedDBsProducers(copiesDir(chaindataDir))
	for _, component := range byComponents {
		if err := copyComponent(dbTypes, tmpDbTypes, component, flushID); err != nil {
			return fmt.Errorf("failed to transform component: %w", err)
		}
	}
	for _, rename := range plan.Renames {
		// the new type may need the marker that the old one doesn't need
		if err := writeFlushID(dbTypes, rename.Old, flushID); err != nil {
			return err
		}
		if flushID != nil {
			// These databases are outside the working tree synced by writePlan.
			if err := syncTree(dbPath(chaindataDir, rename.Old)); err != nil {
				return err
			}
		}
	}
	if _, err := integration.ReadFlushID(copiesDir(chaindataDir), checkCache); err != nil {
		return fmt.Errorf("failed to open the copies: %w", err)
	}
	if err := writePlan(chaindataDir, plan); err != nil {
		return err
	}
	// Once the plan is published, fresh runs and retries share one cleanup.
	preparing = false
	return finishTransform(chaindataDir)
}

type dbMigrationEntry struct {
	Req string
	Old multidb.Route
	New multidb.Route
}

type dbMigrationEntries []dbMigrationEntry

func (ee *dbMigrationEntries) Pop() *dbMigrationEntry {
	l := len(*ee)
	if l == 0 {
		return nil
	}
	res := &(*ee)[l-1]
	*ee = (*ee)[:l-1]
	return res
}

var dbLocatorOf = multidb.DBLocatorOf

func readRoutes(cfg *config, dbTypes map[multidb.TypeName]kvdb.FullDBProducer) (map[string]dbMigrationEntry, error) {
	router, err := multidb.NewProducer(dbTypes, cfg.DBs.Routing.Table, integration.TablesKey)
	if err != nil {
		return nil, err
	}
	byReq := make(map[string]dbMigrationEntry)

	for typ, producer := range dbTypes {
		for _, dbName := range producer.Names() {
			db, err := producer.OpenDB(dbName)
			if err != nil {
				return nil, fmt.Errorf("failed to open DB %s: %w", dbName, err)
			}
			tables, err := multidb.ReadTablesList(db, integration.TablesKey)
			if err := errors.Join(err, db.Close()); err != nil {
				return nil, fmt.Errorf("failed to read tables list for %s: %w", dbName, err)
			}
			for _, t := range tables {
				if other, ok := byReq[t.Req]; ok {
					return nil, fmt.Errorf("both %s/%s and %s/%s have the table of %s", other.Old.Type, other.Old.Name, typ, dbName, t.Req)
				}
				oldRoute := multidb.Route{
					Type:  typ,
					Name:  dbName,
					Table: t.Table,
				}
				newRoute := router.RouteOf(t.Req)
				newRoute.NoDrop = false
				byReq[t.Req] = dbMigrationEntry{
					Req: t.Req,
					New: newRoute,
					Old: oldRoute,
				}
			}
		}
	}
	return byReq, nil
}

// writeMetadata writes the lists of tables and the flush markers of the new databases.
func writeMetadata(dbTypes map[multidb.TypeName]kvdb.FullDBProducer, byReq map[string]dbMigrationEntry, flushID []byte) error {
	records := make(map[multidb.DBLocator][]multidb.TableRecord, 0)
	for _, e := range byReq {
		records[dbLocatorOf(e.New)] = append(records[dbLocatorOf(e.New)], multidb.TableRecord{
			Req:   e.Req,
			Table: e.New.Table,
		})
	}
	for locator, tables := range records {
		db, err := dbTypes[locator.Type].OpenDB(locator.Name)
		if err != nil {
			return err
		}
		err = multidb.WriteTablesList(db, integration.TablesKey, tables)
		if err := errors.Join(err, db.Close()); err != nil {
			return err
		}
		if err := writeFlushID(dbTypes, locator, flushID); err != nil {
			return err
		}
	}
	return nil
}

// writeFlushID writes the flush marker, so that a node accepts the database with
// the other ones.
func writeFlushID(dbTypes map[multidb.TypeName]kvdb.FullDBProducer, locator multidb.DBLocator, flushID []byte) error {
	if flushID == nil {
		return nil
	}
	db, err := dbTypes[locator.Type].OpenDB(locator.Name)
	if err != nil {
		return err
	}
	return errors.Join(db.Put(integration.FlushIDKey, flushID), db.Close())
}

func interchangeableType(a_, b_ multidb.TypeName, types map[multidb.TypeName]kvdb.FullDBProducer) bool {
	for t_ := range types {
		a, b, t := string(a_), string(b_), string(t_)
		t = strings.TrimSuffix(t, "fsh")
		t = strings.TrimSuffix(t, "flg")
		t = strings.TrimSuffix(t, "drc")
		if strings.HasPrefix(a, t) && strings.HasPrefix(b, t) {
			return true
		}
	}
	return false
}

// onlyRename returns whether the component is one database that only gets another
// name.
func onlyRename(dbTypes map[multidb.TypeName]kvdb.FullDBProducer, byReq map[string]dbMigrationEntry) (rename dbRename, ok bool) {
	if len(separateIntoDBs(byReq)) != 2 {
		return dbRename{}, false
	}
	for _, e := range byReq {
		if rename.Old.Type == "" {
			rename = dbRename{dbLocatorOf(e.Old), dbLocatorOf(e.New)}
		}
		if dbLocatorOf(e.Old) != rename.Old || dbLocatorOf(e.New) != rename.New || e.Old.Table != e.New.Table ||
			!interchangeableType(rename.Old.Type, rename.New.Type, dbTypes) {
			return dbRename{}, false
		}
	}
	return rename, true
}

// copyComponent copies all tables, and compares the copies with the originals.
func copyComponent(dbTypes, tmpDbTypes map[multidb.TypeName]kvdb.FullDBProducer, byReq map[string]dbMigrationEntry, flushID []byte) error {
	byOldDB := make(map[multidb.DBLocator][]dbMigrationEntry)
	for _, e := range byReq {
		byOldDB[dbLocatorOf(e.Old)] = append(byOldDB[dbLocatorOf(e.Old)], e)
		if err := copyDBTable(dbTypes, tmpDbTypes, e); err != nil {
			return fmt.Errorf("failed to copy %s: %w", e.Req, err)
		}
	}
	for old, entries := range byOldDB {
		if err := verifyDB(dbTypes, tmpDbTypes, old, entries); err != nil {
			return fmt.Errorf("failed to verify the copy of %s/%s: %w", old.Type, old.Name, err)
		}
	}
	return writeMetadata(tmpDbTypes, byReq, flushID)
}

func copyDBTable(dbTypes, tmpDbTypes map[multidb.TypeName]kvdb.FullDBProducer, e dbMigrationEntry) (err error) {
	oldDB, err := dbTypes[e.Old.Type].OpenDB(e.Old.Name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, oldDB.Close()) }()
	tmpDB, err := tmpDbTypes[e.New.Type].OpenDB(e.New.Name)
	if err != nil {
		return err
	}
	// The batch is explicitly flushed below. Closing the wrapper would
	// retry a failed write and could leave the underlying store open.
	defer func() { err = errors.Join(err, tmpDB.Close()) }()
	newDB := batched.Wrap(tmpDB)

	newHumanName := path.Join("transform", string(e.New.Type), e.New.Name)
	log.Info("Copying DB table", "req", e.Req, "old_db", path.Join(string(e.Old.Type), e.Old.Name), "old_table", e.Old.Table,
		"new_db", newHumanName, "new_table", e.New.Table)
	newTable := table.New(newDB, []byte(e.New.Table))
	if err := copyTable(oldDB, []byte(e.Old.Table), newTable); err != nil {
		return err
	}
	if err := newDB.Flush(); err != nil {
		return err
	}
	if err := compactdb.Compact(newTable, newHumanName); err != nil {
		return fmt.Errorf("compaction failed: %w", err)
	}
	return nil
}

func isMetadata(key []byte) bool { return bytes.HasPrefix(key, integration.MetadataPrefix) }

// copyTable copies the records of a table, without the metadata of its database.
func copyTable(from kvdb.Iteratee, prefix []byte, to kvdb.Writer) error {
	const batchKeys = 100000
	keys := make([][]byte, 0, batchKeys)
	values := make([][]byte, 0, batchKeys)
	it := from.NewIterator(prefix, nil)
	defer it.Release()

	for next := true; next; {
		for len(keys) < batchKeys {
			next = it.Next()
			if !next {
				break
			}
			if isMetadata(it.Key()) {
				continue
			}
			keys = append(keys, common.CopyBytes(it.Key()[len(prefix):]))
			values = append(values, common.CopyBytes(it.Value()))
		}
		for i := range keys {
			if err := to.Put(keys[i], values[i]); err != nil {
				return err
			}
		}
		keys = keys[:0]
		values = values[:0]
	}
	return it.Error()
}

// verifyDB checks that the copied tables have the same records as the original
// database, and that it has no records outside of these tables.
func verifyDB(dbTypes, tmpDbTypes map[multidb.TypeName]kvdb.FullDBProducer, old multidb.DBLocator, entries []dbMigrationEntry) (err error) {
	log.Info("Verifying DB", "old_db", path.Join(string(old.Type), old.Name))
	oldDB, err := dbTypes[old.Type].OpenDB(old.Name)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, oldDB.Close()) }()
	copies := make(map[string]kvdb.Iteratee, len(entries))
	for _, e := range entries {
		tmpDB, openErr := tmpDbTypes[e.New.Type].OpenDB(e.New.Name)
		if openErr != nil {
			return openErr
		}
		defer func() { err = errors.Join(err, tmpDB.Close()) }()
		copies[e.Old.Table] = table.New(tmpDB, []byte(e.New.Table))
	}
	return verifyTables(oldDB, copies)
}

// verifyTables compares a database with the copies of its tables, by their prefix.
func verifyTables(original kvdb.Iteratee, copies map[string]kvdb.Iteratee) error {
	iterators := make(map[string]kvdb.Iterator, len(copies))
	for prefix, copied := range copies {
		it := copied.NewIterator(nil, nil)
		defer it.Release()
		iterators[prefix] = it
	}
	want := original.NewIterator(nil, nil)
	defer want.Release()
	for want.Next() {
		if isMetadata(want.Key()) {
			continue
		}
		var got kvdb.Iterator
		var key []byte
		for prefix, it := range iterators { // no prefix is a part of another one
			if bytes.HasPrefix(want.Key(), []byte(prefix)) {
				got, key = it, want.Key()[len(prefix):]
			}
		}
		if got == nil {
			return fmt.Errorf("the key %x isn't in a table of the database. Keep the originals and "+
				"check the database layout with a maintainer before retrying", want.Key())
		}
		if !got.Next() || !bytes.Equal(got.Key(), key) {
			return errors.Join(got.Error(), fmt.Errorf("the copy doesn't have the same keys, first at %x", want.Key()))
		}
		if !bytes.Equal(got.Value(), want.Value()) {
			return fmt.Errorf("the copy has another value for the key %x", want.Key())
		}
	}
	if err := want.Error(); err != nil {
		return err
	}
	for _, got := range iterators {
		if got.Next() {
			return fmt.Errorf("the copy has the key %x that the original doesn't have", got.Key())
		}
		if err := got.Error(); err != nil {
			return err
		}
	}
	return nil
}

func separateIntoDBs(byReq map[string]dbMigrationEntry) map[multidb.DBLocator]map[string]dbMigrationEntry {
	byDB := make(map[multidb.DBLocator]map[string]dbMigrationEntry)
	for _, e := range byReq {
		if byDB[dbLocatorOf(e.Old)] == nil {
			byDB[dbLocatorOf(e.Old)] = make(map[string]dbMigrationEntry)
		}
		byDB[dbLocatorOf(e.Old)][e.Req] = e
		if byDB[dbLocatorOf(e.New)] == nil {
			byDB[dbLocatorOf(e.New)] = make(map[string]dbMigrationEntry)
		}
		byDB[dbLocatorOf(e.New)][e.Req] = e
	}
	return byDB
}
