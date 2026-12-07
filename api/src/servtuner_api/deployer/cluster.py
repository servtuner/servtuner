"""The cluster a Deployer works on, over lightkube with the pod's in-cluster config."""

from __future__ import annotations

import base64
from collections.abc import Mapping
from typing import Any

from servtuner_api.deployer.base import (
    HTTP_FORBIDDEN,
    HTTP_NOT_FOUND,
    ForbiddenError,
    ObjectRef,
    ResourceTypeMissingError,
)
from servtuner_api.deployer.manifests import MANAGED_BY
from servtuner_api.kubernetes_decoders import prepare_decoders


class LightkubeManagedCluster:
    """``ManagedCluster`` over lightkube with the pod's in-cluster config.

    Manifests go through ``codecs.from_dict``; cert-manager's Certificate and the
    Prometheus Operator's PodMonitor are registered as generic resources.
    """

    def __init__(self, client: Any | None = None) -> None:
        prepare_decoders()
        from lightkube import Client
        from lightkube.generic_resource import create_namespaced_resource

        create_namespaced_resource("cert-manager.io", "v1", "Certificate", "certificates")
        create_namespaced_resource("monitoring.coreos.com", "v1", "PodMonitor", "podmonitors")
        self._client = client or Client(field_manager=MANAGED_BY)

    def _resource(self, ref: ObjectRef) -> Any:
        from lightkube.codecs import resource_registry

        return resource_registry.load(ref.api_version, ref.kind)

    def get(self, ref: ObjectRef) -> dict[str, Any] | None:
        from lightkube import ApiError

        try:
            found = self._client.get(self._resource(ref), ref.name, namespace=ref.namespace)
        except ApiError as error:
            if error.status.code == HTTP_NOT_FOUND:
                return None
            raise
        except Exception as error:
            _raise_if_type_missing(error, ref.kind)
            raise
        return dict(found.to_dict())

    def apply(self, manifest: dict[str, Any]) -> None:
        from lightkube import codecs

        try:
            self._client.apply(codecs.from_dict(manifest), field_manager=MANAGED_BY, force=True)
        except Exception as error:
            _raise_if_type_missing(error, manifest["kind"])
            raise

    def delete(self, ref: ObjectRef) -> None:
        from lightkube import ApiError

        try:
            self._client.delete(self._resource(ref), ref.name, namespace=ref.namespace)
        except ApiError as error:
            if error.status.code != HTTP_NOT_FOUND:
                raise

    def scale(self, namespace: str, name: str, replicas: int) -> None:
        from lightkube.resources.apps_v1 import Deployment
        from lightkube.types import PatchType

        self._client.patch(
            Deployment,
            name,
            {"spec": {"replicas": replicas}},
            namespace=namespace,
            patch_type=PatchType.MERGE,
        )

    def pods(self, namespace: str, labels: Mapping[str, str]) -> list[dict[str, Any]]:
        from lightkube.resources.core_v1 import Pod

        # lightkube's selector values are wider than str, and dict is invariant.
        selector: dict[str, Any] = dict(labels)
        return [
            dict(pod.to_dict())
            for pod in self._client.list(Pod, namespace=namespace, labels=selector)
        ]

    def labelled(
        self, api_version: str, kind: str, namespace: str, labels: Mapping[str, str]
    ) -> list[dict[str, Any]]:
        return self._list(api_version, kind, namespace, labels)

    def cluster_wide(self, api_version: str, kind: str) -> list[dict[str, Any]]:
        return self._list(api_version, kind, None, {})

    def _list(
        self, api_version: str, kind: str, namespace: str | None, labels: Mapping[str, str]
    ) -> list[dict[str, Any]]:
        from lightkube import ApiError
        from lightkube.codecs import resource_registry

        selector: dict[str, Any] = dict(labels)
        try:
            # Any: lightkube's overloads want one known class, and this kind is chosen at runtime.
            resource: Any = resource_registry.load(api_version, kind)
            found = self._client.list(resource, namespace=namespace, labels=selector)
            return [dict(item.to_dict()) for item in found]
        except ApiError as error:
            if error.status.code == HTTP_FORBIDDEN:
                raise ForbiddenError(kind) from error
            raise
        except Exception as error:
            _raise_if_type_missing(error, kind)
            raise

    def log(self, namespace: str, pod: str, container: str, tail_lines: int) -> str:
        return "".join(
            self._client.log(
                pod, namespace=namespace, container=container, tail_lines=tail_lines, newlines=True
            )
        )

    def secret_value(self, namespace: str, name: str, key: str) -> str | None:
        from lightkube import ApiError
        from lightkube.resources.core_v1 import Secret

        try:
            secret = self._client.get(Secret, name, namespace=namespace)
        except ApiError as error:
            if error.status.code == HTTP_NOT_FOUND:
                return None
            raise
        encoded = (secret.data or {}).get(key)
        return None if encoded is None else base64.b64decode(encoded).decode()


def _raise_if_type_missing(error: Exception, kind: str) -> None:
    """A 404 that is not a Kubernetes Status object (lightkube then raises the bare httpx error):
    the path itself is unknown, so the cluster serves no such kind. A Status 404 (an absent object
    or namespace) is lightkube's ApiError and is left alone."""
    from lightkube import ApiError

    response = getattr(error, "response", None)
    if not isinstance(error, ApiError) and getattr(response, "status_code", None) == HTTP_NOT_FOUND:
        raise ResourceTypeMissingError(kind) from error
