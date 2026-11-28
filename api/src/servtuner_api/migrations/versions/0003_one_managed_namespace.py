"""Many managed servers per namespace: drop the unique constraint on managed_targets.namespace.

servtuner 0.2 deploys every Kubernetes managed server in one managed namespace, and host targets
may share their series' namespace label, so only names stay unique. Postgres named the
constraint from its table and column when 0001 created it.

Revision ID: 0003
Revises: 0002
"""

from alembic import op

revision = "0003"
down_revision = "0002"

CONSTRAINT = "managed_targets_namespace_key"


def upgrade() -> None:
    op.drop_constraint(CONSTRAINT, "managed_targets", type_="unique")


def downgrade() -> None:
    # Fails while two managed targets share a namespace: delete one first.
    op.create_unique_constraint(CONSTRAINT, "managed_targets", ["namespace"])
