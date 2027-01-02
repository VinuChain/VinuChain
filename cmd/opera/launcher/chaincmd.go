package launcher

import (
	"github.com/ethereum/go-ethereum/cmd/utils"
	"gopkg.in/urfave/cli.v1"
)

var (
	EvmExportMode = cli.StringFlag{
		Name:  "export.evm.mode",
		Usage: `EVM export mode ("full" or "ext-mpt" or "mpt")`,
		Value: "mpt",
	}
	EvmExportExclude = cli.StringFlag{
		Name:  "export.evm.exclude",
		Usage: `DB of EVM keys to exclude from genesis`,
	}
	GenesisExportSections = cli.StringFlag{
		Name:  "export.sections",
		Usage: `Genesis sections to export separated by comma (e.g. "brs-1" or "ers" or "evm-2")`,
		Value: "brs,ers,evm",
	}
	importCommand = cli.Command{
		Name:      "import",
		Usage:     "Import a blockchain file",
		ArgsUsage: "<subcommand> <filename> [<filename> ...]",
		Category:  "MISCELLANEOUS COMMANDS",
		Description: `
    opera import events

Use 'opera import events', 'opera import evm' or 'opera import txtraces'.
See the subcommand help for input formats and progress reporting.`,

		Subcommands: []cli.Command{
			{
				Action:    utils.MigrateFlags(importEvents),
				Name:      "events",
				Usage:     "Import blockchain events",
				ArgsUsage: "<filename> [<filename> ...]",
				Flags: []cli.Flag{
					DataDirFlag,
				},
				Description: `
Submit events from RLP-encoded files to the node for validation. The submitted
count covers records in completed batches and can include duplicate, rejected
or still-buffered events. It does not confirm how many events the node stored.
Read, decode and enqueue errors stop the command. Once the header is read,
errors report how many records were submitted from that file.
A plain file cut exactly between events can look complete. Compare the
submitted count with the export count to check the number of records read.
A .gz file also detects a missing gzip trailer.`,
			},
			{
				Action:    utils.MigrateFlags(importEvm),
				Name:      "evm",
				Usage:     "Import EVM storage",
				ArgsUsage: "<filename> (<filename 2> ... <filename N>)",
				Flags: []cli.Flag{
					DataDirFlag,
				},
				Description: `
    opera import evm

The import command imports EVM storage (trie nodes, code, preimages) from files.`,
			},
			{
				Name:      "txtraces",
				Usage:     "Import transaction traces",
				ArgsUsage: "<filename>",
				Action:    utils.MigrateFlags(importTxTraces),
				Flags: []cli.Flag{
					DataDirFlag,
				},
				Description: `
    opera import txtraces

Supply exactly one nonempty filename. Keep the file unchanged during import.
Imported traces replace entries with matching transaction hashes, including
earlier entries in the file. Each encoded record may be at most 600 MiB.
Read, decode and write errors stop the import. During record processing, the
error includes the count already written. A plain file cut exactly between
traces can look complete. Compare the import and export counts, or use .gz
to detect a missing gzip trailer.`,
			},
		},
	}
	exportCommand = cli.Command{
		Name:     "export",
		Usage:    "Export blockchain",
		Category: "MISCELLANEOUS COMMANDS",

		Subcommands: []cli.Command{
			{
				Name:      "events",
				Usage:     "Export blockchain events",
				ArgsUsage: "<filename> [<epochFrom> <epochTo>]",
				Action:    utils.MigrateFlags(exportEvents),
				Flags: []cli.Flag{
					DataDirFlag,
				},
				Description: `
    opera export events

Requires a first argument of the file to write to.
Optional second and third arguments control the first and
last epoch to write. If the file ends with .gz, the output will
be gzipped
`,
			},
			{
				Name:      "genesis",
				Usage:     "Export current state into a genesis file",
				ArgsUsage: "<filename or dry-run> [<epochFrom> <epochTo>] [--export.evm.mode=MODE --export.evm.exclude=DB_PATH --export.sections=A,B,C]",
				Action:    utils.MigrateFlags(exportGenesis),
				Flags: []cli.Flag{
					DataDirFlag,
					EvmExportMode,
					EvmExportExclude,
					GenesisExportSections,
				},
				Description: `
    opera export genesis

Export current state into a genesis file.
Requires a first argument of the file to write to.
Optional second and third arguments control the first and
last epoch to write.
Pass dry-run instead of filename for calculation of hashes without exporting data.
EVM export mode is configured with --export.evm.mode.
`,
			},
			{
				Name:      "evm-keys",
				Usage:     "Export EVM node keys",
				ArgsUsage: "<directory>",
				Action:    utils.MigrateFlags(exportEvmKeys),
				Flags: []cli.Flag{
					DataDirFlag,
				},
				Description: `
    opera export evm-keys

Requires a first argument of the DB directory to write to.
`,
			},
			{
				Name:      "txtraces",
				Usage:     "Export stored transaction traces",
				ArgsUsage: "<filename> [<blockFrom> [<blockTo>]]",
				Action:    utils.MigrateFlags(exportTxTraces),
				Flags: []cli.Flag{
					DataDirFlag,
				},
				Description: `
    opera export txtraces traces.gz 100 200

Choose a new regular file or an existing named pipe or device. A .gz suffix
enables gzip compression. Without bounds, export all stored traces, including
unrelated imports. With bounds, export only traces for transactions in the
specified blocks. Block zero has no transactions. Bounds are inclusive.
A missing or later end defaults to the latest block. Ranges skip missing
blocks and report the number skipped. A trace record over the 600 MiB import
limit stops the export.

Do not write to the same destination concurrently. When the filesystem
reports hard links as unsupported, another writer can create a file between
the final check and the rename and have its file overwritten.

An interruption can leave an incomplete .partial or .partial.gz file. If the
final link or rename fails, import the complete file from the reported path.
If only temporary-file cleanup fails, both names refer to the same complete
file. Remove the extra name without editing it. If directory sync fails or is
unsupported, verify the backup before deleting traces. Pipes and devices
receive output directly and may contain partial data on failure.
`,
			},
		},
	}

	deleteTxTracesCommand = cli.Command{
		Name:     "delete",
		Usage:    "Delete blockchain data",
		Category: "MISCELLANEOUS COMMANDS",

		Subcommands: []cli.Command{
			{
				Name:      "txtraces",
				Usage:     "Delete transaction traces",
				ArgsUsage: "<blockFrom> <blockTo>",
				Action:    utils.MigrateFlags(deleteTxTraces),
				Flags: []cli.Flag{
					DataDirFlag,
				},
				Description: `
    opera delete txtraces 100 200

Supply both block numbers in increasing or equal order. Both are included.
The command caps the end at the latest block and reports missing blocks.
Deletion can stop partway through a block. Traces from earlier blocks and
some traces from the reported block may already be gone. After fixing the
error, rerun the range or restore a backup. Use 'opera export txtraces'
first to keep a copy. Recreating traces requires the historical state.
`,
			},
		},
	}
	checkCommand = cli.Command{
		Name:     "check",
		Usage:    "Check blockchain",
		Category: "MISCELLANEOUS COMMANDS",

		Subcommands: []cli.Command{
			{
				Name:   "evm",
				Usage:  "Check EVM storage",
				Action: utils.MigrateFlags(checkEvm),
				Flags: []cli.Flag{
					DataDirFlag,
				},
				Description: `
    opera check evm

Checks EVM storage roots and code hashes
`,
			},
		},
	}
)
