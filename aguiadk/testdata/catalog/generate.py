# Regenerate fixture.json from django-spec-agents' own build_tool_catalog:
#   uv run --no-project --with django-spec-agents==0.33.0 python generate.py > fixture.json
import datetime
import enum
import json
from typing import Annotated, Literal

import django
from django.conf import settings

settings.configure(USE_I18N=False)
django.setup()

from django.db import models  # noqa: E402
from pydantic import Field  # noqa: E402

from django_spec_agents import (  # noqa: E402
    SchemaStrategy,
    ToolRegistry,
    build_tool_catalog,
    tool,
)


class Status(models.TextChoices):
    OPEN = "open", "Open"
    DONE = "done", "Done"


class Colour(enum.Enum):
    RED = "red"
    BLUE = "blue"


registry = ToolRegistry()


@tool(registry, summary="File a ticket")
def file_ticket(
    title: Annotated[str, Field(title="Ticket title")],
    due_date: datetime.date,
    status: Status,
    priority: Literal["low", "high"],
    note: Annotated[str, Field(title="Note text", json_schema_extra={"x-hidden": True})],
    secret: Annotated[str, Field(json_schema_extra={"x-hidden": True})],
    colour: Colour,
    count: int = 1,
    assignee: str | None = None,
    reviewed_at: datetime.datetime | None = None,
    plain_title: Annotated[str, Field(title="Plain title")] = "",
) -> dict:
    """File a ticket."""
    return {}


class Labelled(enum.Enum):
    LOW = 1
    HIGH = 2


@tool(registry, schema_strategy=SchemaStrategy.PYDANTIC)
def schedule(
    when: datetime.date,
    level: Labelled,
    maybe_level: Labelled | None = None,
    hidden_when: Annotated[datetime.date | None, Field(json_schema_extra={"x-hidden": True})] = None,
    kind: Literal["a", "b"] = "a",
    named: Annotated[str, Field(title="Display name")] = "",
) -> str:
    """Schedule something, through pydantic's own schema."""
    return ""


@tool(registry)
def ping(message: str) -> str:
    """Answer a ping."""
    return message


rows = build_tool_catalog(registry)
schemas = {binding.spec.name: binding.input_schema for binding in registry}
fixture = [{"input": schemas[row["name"]], "row": row} for row in rows]
print(json.dumps(fixture, indent=2, sort_keys=True))
