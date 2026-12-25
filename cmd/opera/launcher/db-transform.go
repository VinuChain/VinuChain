package launcher

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"time"

	"github.com/Fantom-foundation/lachesis-base/common/bigendian"
	"github.com/Fantom-foundation/lachesis-base/kvdb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/batched"
	"github.com/Fantom-foundation/lachesis-base/kvdb/multidb"
	"github.com/Fantom-foundation/lachesis-base/kvdb/table"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/log"
	"gopkg.in/urfave/cli.v1"

	"github.com/Fantom-foundation/go-opera/integration"
	"github.com/Fantom-foundation/go-opera/utils/compactdb"
)

func dbTransform(ctx *cli.Context) error {
	return transformDBs(makeAllConfigs(ctx))
}

func transformDBs(cfg *config) error {
	chaindataDir := path.Join(cfg.Node.DataDir, "chaindata")
	if err := integration.CheckTransformFinished(chaindataDir); err != nil {
		return err
	}
	if err := checkOldTransformDir(path.Join(cfg.Node.DataDir, "tmp")); err != nil {
		return err
	}
	// without original databases in it, the working folder has only copies
	workDir := integration.TransformDir(chaindataDir)
	if err := os.RemoveAll(workDir); err != nil {
		return err
	}
	defer func() {
		if integration.CheckTransformFinished(chaindataDir) == nil {
			_ = os.RemoveAll(workDir)
		}
	}()

	// get supported DB producers
	dbTypes := makeUncheckedCachedDBsProducers(chaindataDir)

	byReq, err := readRoutes(cfg, dbTypes)
	if err != nil {
		log.Crit("Failed to read routes", "err", err)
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
				log.Crit("New DB layout is contradictory", "db_type", e0.New.Type, "db_name", e0.New.Name,
					"req0", e0.Req, "req1", e1.Req, "table0", e0.New.Table, "table1", e1.New.Table)
			}
		}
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

	integration.MakeDBDirs(copiesDir(chaindataDir))
	types := make(map[multidb.TypeName]bool)
	for _, component := range byComponents {
		for _, e := range component {
			types[e.Old.Type] = true
			types[e.New.Type] = true
		}
	}
	if err := checkMovable(chaindataDir, types); err != nil {
		return err
	}
	tmpDbTypes := makeUncheckedCachedDBsProducers(copiesDir(chaindataDir))
	for _, component := range byComponents {
		err := transformComponent(chaindataDir, dbTypes, tmpDbTypes, component)
		if err != nil {
			return fmt.Errorf("failed to transform component: %v", err)
		}
	}
	id := bigendian.Uint64ToBytes(uint64(time.Now().UnixNano()))
	for typ, producer := range dbTypes {
		err := clearDirtyFlags(id, producer)
		if err != nil {
			return fmt.Errorf("failed to write clean FlushID for type %s: %v", typ, err)
		}
	}

	log.Info("DB transformation is complete")

	return nil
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
				return nil, fmt.Errorf("failed to open DB %s: %v", dbName, err)
			}
			defer func() { _ = db.Close() }()
			tables, err := multidb.ReadTablesList(db, integration.TablesKey)
			if err != nil {
				return nil, fmt.Errorf("failed to read tables list for %s: %v", dbName, err)
			}
			for _, t := range tables {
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

func writeCleanTableRecords(dbTypes map[multidb.TypeName]kvdb.FullDBProducer, byReq map[string]dbMigrationEntry) error {
	records := make(map[multidb.DBLocator][]multidb.TableRecord, 0)
	for _, e := range byReq {
		records[dbLocatorOf(e.New)] = append(records[dbLocatorOf(e.New)], multidb.TableRecord{
			Req:   e.Req,
			Table: e.New.Table,
		})
	}
	written := make(map[multidb.DBLocator]bool)
	for _, e := range byReq {
		if written[dbLocatorOf(e.New)] {
			continue
		}
		written[dbLocatorOf(e.New)] = true

		db, err := dbTypes[e.New.Type].OpenDB(e.New.Name)
		if err != nil {
			return err
		}
		err = multidb.WriteTablesList(db, integration.TablesKey, records[dbLocatorOf(e.New)])
		if err := errors.Join(err, db.Close()); err != nil {
			return err
		}
	}
	return nil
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

func transformComponent(chaindataDir string, dbTypes, tmpDbTypes map[multidb.TypeName]kvdb.FullDBProducer, byReq map[string]dbMigrationEntry) error {
	byDB := separateIntoDBs(byReq)
	// if it can be transformed just by DB renaming
	if len(byDB) == 2 {
		oldDB := multidb.DBLocator{}
		newDB := multidb.DBLocator{}
		ok := true
		for _, e := range byReq {
			if len(oldDB.Type) == 0 {
				oldDB = dbLocatorOf(e.Old)
				newDB = dbLocatorOf(e.New)
			}
			if !interchangeableType(oldDB.Type, newDB.Type, dbTypes) || e.Old.Table != e.New.Table || e.New.Name != newDB.Name ||
				e.Old.Name != oldDB.Name || e.Old.Type != oldDB.Type || e.New.Type != newDB.Type {
				ok = false
				break
			}
		}
		if ok {
			oldPath := dbPath(chaindataDir, oldDB)
			newPath := dbPath(chaindataDir, newDB)
			log.Info("Renaming DB", "old", oldPath, "new", newPath)
			if err := os.MkdirAll(path.Dir(newPath), 0700); err != nil {
				return err
			}
			return renameDB(oldPath, newPath)
		}
	}

	// copy all tables, and compare the copies with the originals
	for _, e := range byReq {
		if err := copyDBTable(dbTypes, tmpDbTypes, e); err != nil {
			return fmt.Errorf("failed to copy %s: %w", e.Req, err)
		}
	}
	for _, e := range byReq {
		if err := verifyDBTable(dbTypes, tmpDbTypes, e); err != nil {
			return fmt.Errorf("failed to verify the copy of %s: %w", e.Req, err)
		}
	}
	if err := writeCleanTableRecords(tmpDbTypes, byReq); err != nil {
		return err
	}
	if err := syncFiles(copiesDir(chaindataDir)); err != nil {
		return err
	}

	originals := make(map[multidb.DBLocator]bool)
	copies := make(map[multidb.DBLocator]bool)
	for _, e := range byReq {
		originals[dbLocatorOf(e.Old)] = true
		copies[dbLocatorOf(e.New)] = true
	}
	return replaceDBs(chaindataDir, originals, copies)
}

// openTables opens the original and the new table of an entry. The caller must
// call closeAll and check its error.
func openTables(dbTypes, tmpDbTypes map[multidb.TypeName]kvdb.FullDBProducer, e dbMigrationEntry) (oldTable, newTable *table.Table, newDB *batched.Store, closeAll func() error, err error) {
	oldDB, err := dbTypes[e.Old.Type].OpenDB(e.Old.Name)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	tmpDB, err := tmpDbTypes[e.New.Type].OpenDB(e.New.Name)
	if err != nil {
		return nil, nil, nil, nil, errors.Join(err, oldDB.Close())
	}
	newDB = batched.Wrap(tmpDB)
	return table.New(oldDB, []byte(e.Old.Table)), table.New(newDB, []byte(e.New.Table)), newDB,
		func() error { return errors.Join(newDB.Close(), oldDB.Close()) }, nil
}

func copyDBTable(dbTypes, tmpDbTypes map[multidb.TypeName]kvdb.FullDBProducer, e dbMigrationEntry) (err error) {
	oldTable, newTable, newDB, closeAll, err := openTables(dbTypes, tmpDbTypes, e)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeAll()) }()

	newHumanName := path.Join("transform", string(e.New.Type), e.New.Name)
	log.Info("Copying DB table", "req", e.Req, "old_db", path.Join(string(e.Old.Type), e.Old.Name), "old_table", e.Old.Table,
		"new_db", newHumanName, "new_table", e.New.Table)
	if err := copyTable(oldTable, newTable); err != nil {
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

func verifyDBTable(dbTypes, tmpDbTypes map[multidb.TypeName]kvdb.FullDBProducer, e dbMigrationEntry) (err error) {
	oldTable, newTable, _, closeAll, err := openTables(dbTypes, tmpDbTypes, e)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeAll()) }()
	log.Info("Verifying DB table", "req", e.Req)
	return verifyTable(oldTable, newTable)
}

func copyTable(from kvdb.Iteratee, to kvdb.Writer) error {
	const batchKeys = 100000
	keys := make([][]byte, 0, batchKeys)
	values := make([][]byte, 0, batchKeys)
	it := from.NewIterator(nil, nil)
	defer it.Release()

	for next := true; next; {
		for len(keys) < batchKeys {
			next = it.Next()
			if !next {
				break
			}
			keys = append(keys, common.CopyBytes(it.Key()))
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

// verifyTable checks that the copy has all records of the original. It can have
// more, because a table without a prefix includes the other tables of its DB.
func verifyTable(original, copied kvdb.Iteratee) error {
	want := original.NewIterator(nil, nil)
	defer want.Release()
	got := copied.NewIterator(nil, nil)
	defer got.Release()

	for want.Next() {
		found := false
		for !found && got.Next() {
			order := bytes.Compare(got.Key(), want.Key())
			if order > 0 {
				break
			}
			found = order == 0
		}
		if err := got.Error(); err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the copy doesn't have the key %x", want.Key())
		}
		if !bytes.Equal(got.Value(), want.Value()) {
			return fmt.Errorf("the copy has another value for the key %x", want.Key())
		}
	}
	return want.Error()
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
