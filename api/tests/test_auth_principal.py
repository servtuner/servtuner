def test_a_refusal_names_the_roles_that_may_not_the_action() -> None:
    from servtuner_api.auth.principal import Action, Role, refused_because

    assert refused_because(Action.TARGETS_WRITE, Role.VIEWER) == (
        "only admins can do this; you are signed in as a viewer"
    )
    assert refused_because(Action.RUNS_WRITE, Role.VIEWER) == (
        "only operators and admins can do this; you are signed in as a viewer"
    )
    assert refused_because(Action.USERS_ADMIN, Role.OPERATOR) == (
        "only admins can do this; you are signed in as an operator"
    )
    assert refused_because(Action.EVENTS_WRITE, Role.ADMIN) == (
        "only a run's own bench job can do this, with its run token"
    )
    # Every role may read: only a run token is refused it.
    assert refused_because(Action.READ, None) == "only signed-in users can do this"
