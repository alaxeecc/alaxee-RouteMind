"""Schema migration entry point. No data is collected or stored automatically."""
import sqlite3


def migrate(connection: sqlite3.Connection) -> None:
    version = connection.execute('PRAGMA user_version').fetchone()[0]
    if version != 0:
        raise RuntimeError(f'Unsupported schema version: {version}')
    # No tables until the retention and privacy model has been agreed.
