# Regenerate fixture.json from django-spec-agents' own build_tool_catalog:
#   uv run --no-project --with django-spec-agents==0.64.0 python generate.py > fixture.json
import datetime
import enum
import json
from typing import Annotated, Any, Literal

import django
from django.conf import settings

settings.configure(USE_I18N=False)
django.setup()

from django.db import models  # noqa: E402
from pydantic import BaseModel, Field, WithJsonSchema  # noqa: E402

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


class Attendee(BaseModel):
    name: Annotated[str, Field(title="Full name")]
    joined_on: datetime.date
    level: Labelled
    status: Annotated[
        str,
        WithJsonSchema({"oneOf": [{"const": s.value, "title": f"Is {s.label}"} for s in Status]}),
    ]
    token: Annotated[str, Field(json_schema_extra={"x-hidden": True})]


class Room(BaseModel):
    host: Attendee
    code: Annotated[str, Field(json_schema_extra={"x-hidden": True})]
    seats: int


class Folder(BaseModel):
    made_on: Annotated[datetime.date, Field(title="Date made")]
    parent: "Folder | None" = None
    children: list["Folder"] = []


@tool(registry, schema_strategy=SchemaStrategy.PYDANTIC)
def book(
    room: Room,
    attendees: list[Attendee],
    days: list[list[datetime.date]],
    tags: list[str],
    backup: Attendee | None = None,
    secret_room: Annotated[Room | None, Field(json_schema_extra={"x-hidden": True})] = None,
) -> str:
    """Book a room, whose arguments are nested."""
    return ""


@tool(registry, schema_strategy=SchemaStrategy.PYDANTIC)
def move_folder(folder: Folder) -> str:
    """Move a folder, whose schema refers to itself."""
    return ""


def nullable(schema: dict, times: int) -> dict:
    for _ in range(times):
        schema = {"anyOf": [schema, {"type": "null"}]}
    return schema


def listed(schema: dict, times: int) -> dict:
    for _ in range(times):
        schema = {"type": "array", "items": schema}
    return schema


DATE = {"type": "string", "format": "date"}


@tool(registry, schema_strategy=SchemaStrategy.PYDANTIC)
def at_the_bounds(
    seven_hops: Annotated[Any, WithJsonSchema(nullable(DATE, 7))],
    eight_hops: Annotated[Any, WithJsonSchema(nullable(DATE, 8))],
    three_lists: Annotated[Any, WithJsonSchema(listed(DATE, 3))],
    four_lists: Annotated[Any, WithJsonSchema(listed(DATE, 4))],
) -> str:
    """Take what the projection reads last and what it stops before."""
    return ""


rows = build_tool_catalog(registry)
schemas = {binding.spec.name: binding.input_schema for binding in registry}
fixture = [{"input": schemas[row["name"]], "row": row} for row in rows]
print(json.dumps(fixture, indent=2, sort_keys=True))
