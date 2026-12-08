"""Run the api's Alembic migrations to a revision, as the migration tests step through them."""

from alembic import command
from alembic.config import Config
from sqlalchemy import Engine

from servtuner_api.database import MIGRATIONS_DIR


def migrate(engine: Engine, revision: str, *, down: bool = False) -> None:
    config = Config()
    config.set_main_option("script_location", str(MIGRATIONS_DIR))
    with engine.begin() as connection:
        config.attributes["connection"] = connection
        (command.downgrade if down else command.upgrade)(config, revision)
