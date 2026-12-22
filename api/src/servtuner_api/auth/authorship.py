"""What the user who created a row may do now, for work that runs long after their request."""

from typing import Protocol

from servtuner_api.auth.principal import ROLE_ACTIONS, Action, Role


class Roles(Protocol):
    def user_role(self, user_id: str) -> str | None: ...


def author_may(roles: Roles, created_by: str | None, action: Action, *, checks_users: bool) -> bool:
    """Whether a row's author may do ``action``, by their role now (an admin whose account is
    disabled still wrote it as an admin). An author nobody recorded (a row from before user auth)
    is not taken for an admin. With auth.mode none (``checks_users`` false) everyone may."""
    if not checks_users:
        return True
    role = roles.user_role(created_by) if created_by else None
    return role is not None and action in ROLE_ACTIONS[Role(role)]
