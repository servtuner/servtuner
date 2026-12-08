"""Migration 0004 gives each tuning session its managed server's name, where the server exists."""

from collections.abc import Iterator

import pytest
from sqlalchemy import Engine, text
from testcontainers.community.postgres import PostgresContainer

from servtuner_api.database import create_database_engine
from tests.support.migrations import migrate

DATABASE = "session_name_migration"
NOW = "2026-12-08T00:00:00+00:00"


@pytest.fixture
def database(postgres: PostgresContainer) -> Iterator[Engine]:
    admin = create_database_engine(postgres.get_connection_url())
    with admin.connect().execution_options(isolation_level="AUTOCOMMIT") as connection:
        connection.execute(text(f"DROP DATABASE IF EXISTS {DATABASE}"))
        connection.execute(text(f"CREATE DATABASE {DATABASE}"))
    admin.dispose()
    engine = create_database_engine(
        postgres.get_connection_url().rsplit("/", 1)[0] + f"/{DATABASE}"
    )
    migrate(engine, "0003")
    yield engine
    engine.dispose()


def test_sessions_take_their_servers_name_and_a_deleted_one_stays_unknown(
    database: Engine,
) -> None:
    with database.begin() as connection:
        connection.execute(
            text(
                "INSERT INTO managed_targets (id, name, namespace, spec, created_at, updated_at)"
                " VALUES ('m1', 'qwen', 'servtuner-target', '{}', :now, :now)"
            ),
            {"now": NOW},
        )
        for session, target in (("s1", "m1"), ("s2", "gone")):
            connection.execute(
                text(
                    "INSERT INTO tuning_sessions (id, managed_target_id, status, request,"
                    " experiment, boot_results, history, runs_started, created_at, updated_at)"
                    " VALUES (:id, :target, 'done', '{}', 'tune', '[]', '[]', 0, :now, :now)"
                ),
                {"id": session, "target": target, "now": NOW},
            )
    migrate(database, "0004")
    with database.connect() as connection:
        rows = connection.execute(text("SELECT id, managed_target_name FROM tuning_sessions"))
        names = {row[0]: row[1] for row in rows}
    assert names == {"s1": "qwen", "s2": None}
    migrate(database, "0003", down=True)
