"""A tuning session keeps its managed server's name, readable after the server is deleted.

tuning_sessions.managed_target_name is the server's name when the session was created. Sessions
from before take it from their server where it still exists; a server already deleted left no name
to recover, so theirs stays empty.

Revision ID: 0004
Revises: 0003
"""

import sqlalchemy as sa
from alembic import op

revision = "0004"
down_revision = "0003"


def upgrade() -> None:
    op.add_column("tuning_sessions", sa.Column("managed_target_name", sa.String(63), nullable=True))
    op.execute(
        "UPDATE tuning_sessions SET managed_target_name = managed_targets.name"
        " FROM managed_targets WHERE managed_targets.id = tuning_sessions.managed_target_id"
    )


def downgrade() -> None:
    op.drop_column("tuning_sessions", "managed_target_name")
