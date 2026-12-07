-- Synthetic PostgreSQL 16 webinar fixture exported before any browser actions.
-- The launcher substitutes schema and runtime role identifiers in a new disposable database.

--
-- PostgreSQL database dump
--

\restrict MantisSyntheticFullDemoRestore

-- Dumped from database version 16.15
-- Dumped by pg_dump version 16.15

SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

--
-- Name: __DEMO_SCHEMA__; Type: SCHEMA; Schema: -; Owner: -
--

CREATE SCHEMA __DEMO_SCHEMA__;


--
-- Name: fixture_do_not_rebind_removed_attachment_source(); Type: FUNCTION; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE FUNCTION __DEMO_SCHEMA__.fixture_do_not_rebind_removed_attachment_source() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO '__DEMO_SCHEMA__'
    AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM issue_rehearsal_attachment_removals
        WHERE source_instance=NEW.source_instance AND source_entity=NEW.source_entity AND source_file_id=NEW.source_file_id
    ) THEN
        RAISE EXCEPTION 'fixture attachment source was previously removed';
    END IF;
    RETURN NEW;
END
$$;


--
-- Name: fixture_do_not_recreate_removed_attachment(); Type: FUNCTION; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE FUNCTION __DEMO_SCHEMA__.fixture_do_not_recreate_removed_attachment() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO '__DEMO_SCHEMA__'
    AS $$
BEGIN
    IF EXISTS (SELECT 1 FROM issue_rehearsal_attachment_removals WHERE attachment_id=NEW.id) THEN
        RAISE EXCEPTION 'fixture attachment was previously removed';
    END IF;
    RETURN NEW;
END
$$;


--
-- Name: fixture_report_authority_gate(); Type: FUNCTION; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE FUNCTION __DEMO_SCHEMA__.fixture_report_authority_gate() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
        BEGIN
            PERFORM pg_advisory_xact_lock(hashtextextended('report-continuation-authority:' || TG_TABLE_SCHEMA,0));
            RETURN NULL;
        END
        $$;


--
-- Name: fixture_triage_policy_version(); Type: FUNCTION; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE FUNCTION __DEMO_SCHEMA__.fixture_triage_policy_version() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
        BEGIN
            IF NEW.version IS DISTINCT FROM OLD.version THEN
                RAISE EXCEPTION 'triage policy version is managed by the enable switch';
            END IF;
            IF NEW.enabled IS DISTINCT FROM OLD.enabled THEN
                NEW.version := OLD.version + 1;
            END IF;
            RETURN NEW;
        END
        $$;


SET default_tablespace = '';

SET default_table_access_method = heap;

--
-- Name: issue_custom_filter_fields; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_custom_filter_fields (
    project_id uuid NOT NULL,
    legacy_field_id integer NOT NULL,
    kind text NOT NULL,
    read_threshold smallint DEFAULT 25 NOT NULL,
    CONSTRAINT issue_custom_filter_fields_kind_check CHECK ((kind = ANY (ARRAY['text'::text, 'enum'::text, 'date'::text]))),
    CONSTRAINT issue_custom_filter_fields_legacy_field_id_check CHECK ((legacy_field_id > 0))
);


--
-- Name: issue_custom_filter_values; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_custom_filter_values (
    issue_id uuid NOT NULL,
    legacy_field_id integer NOT NULL,
    value text,
    choices text[],
    epoch_date bigint,
    CONSTRAINT issue_custom_filter_values_check CHECK ((num_nonnulls(value, choices, epoch_date) <= 1)),
    CONSTRAINT issue_custom_filter_values_legacy_field_id_check CHECK ((legacy_field_id > 0))
);


--
-- Name: issue_history; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_history (
    id bigint NOT NULL,
    issue_id uuid NOT NULL,
    actor_id text NOT NULL,
    event_type text NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL
);


--
-- Name: issue_history_id_seq; Type: SEQUENCE; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE __DEMO_SCHEMA__.issue_history ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME __DEMO_SCHEMA__.issue_history_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);


--
-- Name: issue_monitors; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_monitors (
    issue_id uuid NOT NULL,
    actor_id text NOT NULL
);


--
-- Name: issue_notes; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_notes (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    issue_id uuid NOT NULL,
    legacy_note_id integer,
    author_id text NOT NULL,
    note text NOT NULL,
    visibility text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone NOT NULL,
    note_version bigint DEFAULT 1 NOT NULL,
    CONSTRAINT fixture_deleted_note_body CHECK (((visibility <> 'deleted'::text) OR (note = ''::text))),
    CONSTRAINT fixture_note_timestamp_order CHECK ((updated_at >= created_at)),
    CONSTRAINT fixture_note_visibility CHECK ((visibility = ANY (ARRAY['public'::text, 'private'::text, 'deleted'::text]))),
    CONSTRAINT issue_notes_body_version_check CHECK ((note_version > 0)),
    CONSTRAINT issue_notes_legacy_note_id_check CHECK ((legacy_note_id > 0))
);


--
-- Name: issue_rehearsal_actor_labels; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_actor_labels (
    actor_id text NOT NULL,
    label text NOT NULL,
    kind text NOT NULL,
    CONSTRAINT issue_rehearsal_actor_labels_actor_id_check CHECK (((length(actor_id) >= 1) AND (length(actor_id) <= 128))),
    CONSTRAINT issue_rehearsal_actor_labels_kind_check CHECK ((kind = ANY (ARRAY['inactive'::text, 'archived'::text]))),
    CONSTRAINT issue_rehearsal_actor_labels_label_check CHECK (((length(btrim(label)) >= 1) AND (length(btrim(label)) <= 128)))
);


--
-- Name: issue_rehearsal_attachment_activity; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_attachment_activity (
    attachment_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    note_id uuid,
    actor_id text NOT NULL,
    event_type text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT issue_rehearsal_attachment_activity_actor_id_check CHECK ((btrim(actor_id) <> ''::text))
);


--
-- Name: issue_rehearsal_attachment_policy; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_attachment_policy (
    project_id uuid NOT NULL,
    enabled boolean NOT NULL,
    upload_threshold smallint NOT NULL,
    allow_reporter_upload boolean NOT NULL,
    max_bytes bigint NOT NULL,
    max_files smallint NOT NULL,
    delete_threshold smallint DEFAULT 55 NOT NULL,
    allow_owner_delete boolean DEFAULT false NOT NULL,
    CONSTRAINT issue_rehearsal_attachment_policy_delete_threshold_check CHECK ((delete_threshold = ANY (ARRAY[10, 25, 40, 55, 70]))),
    CONSTRAINT issue_rehearsal_attachment_policy_max_bytes_check CHECK (((max_bytes >= 1) AND (max_bytes <= 5242880))),
    CONSTRAINT issue_rehearsal_attachment_policy_max_files_check CHECK (((max_files >= 1) AND (max_files <= 4))),
    CONSTRAINT issue_rehearsal_attachment_policy_upload_threshold_check CHECK ((upload_threshold = ANY (ARRAY[10, 25, 40, 55, 70])))
);


--
-- Name: issue_rehearsal_attachment_receipts; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_attachment_receipts (
    actor_id text NOT NULL,
    issue_id uuid NOT NULL,
    note_scope text NOT NULL,
    submission_key text NOT NULL,
    fingerprint bytea NOT NULL,
    attachment_ids uuid[] NOT NULL,
    CONSTRAINT issue_rehearsal_attachment_receipts_actor_id_check CHECK ((btrim(actor_id) <> ''::text)),
    CONSTRAINT issue_rehearsal_attachment_receipts_attachment_ids_check CHECK (((cardinality(attachment_ids) >= 1) AND (cardinality(attachment_ids) <= 4))),
    CONSTRAINT issue_rehearsal_attachment_receipts_fingerprint_check CHECK ((octet_length(fingerprint) = 32)),
    CONSTRAINT issue_rehearsal_attachment_receipts_submission_key_check CHECK (((char_length(submission_key) >= 1) AND (char_length(submission_key) <= 128)))
);


--
-- Name: issue_rehearsal_attachment_removals; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_attachment_removals (
    attachment_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    note_id uuid,
    actor_id text NOT NULL,
    source_instance text,
    source_entity text,
    source_file_id integer,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT issue_rehearsal_attachment_removals_actor_id_check CHECK ((btrim(actor_id) <> ''::text)),
    CONSTRAINT issue_rehearsal_attachment_removals_check CHECK ((num_nonnulls(source_instance, source_entity, source_file_id) = ANY (ARRAY[0, 3]))),
    CONSTRAINT issue_rehearsal_attachment_removals_source_file_id_check CHECK ((source_file_id > 0))
);


--
-- Name: issue_rehearsal_attachments; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_attachments (
    id uuid NOT NULL,
    issue_id uuid NOT NULL,
    note_id uuid,
    author_id text NOT NULL,
    filename text NOT NULL,
    content_type text NOT NULL,
    content bytea NOT NULL,
    byte_count integer NOT NULL,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT issue_rehearsal_attachments_author_id_check CHECK ((btrim(author_id) <> ''::text)),
    CONSTRAINT issue_rehearsal_attachments_check CHECK ((byte_count = octet_length(content))),
    CONSTRAINT issue_rehearsal_attachments_content_type_check CHECK ((btrim(content_type) <> ''::text)),
    CONSTRAINT issue_rehearsal_attachments_filename_check CHECK ((btrim(filename) <> ''::text))
);


--
-- Name: issue_rehearsal_note_activity; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_note_activity (
    note_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    actor_id text NOT NULL,
    event_type text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT issue_rehearsal_note_activity_actor_id_check CHECK ((btrim(actor_id) <> ''::text))
);


--
-- Name: issue_rehearsal_note_deletions; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_note_deletions (
    note_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    version bigint NOT NULL,
    actor_id text NOT NULL,
    previous_visibility text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT issue_rehearsal_note_deletions_actor_id_check CHECK ((btrim(actor_id) <> ''::text)),
    CONSTRAINT issue_rehearsal_note_deletions_previous_visibility_check CHECK ((previous_visibility = ANY (ARRAY['public'::text, 'private'::text]))),
    CONSTRAINT issue_rehearsal_note_deletions_version_check CHECK ((version > 1))
);


--
-- Name: issue_rehearsal_note_policy; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_note_policy (
    project_id uuid NOT NULL,
    add_threshold smallint NOT NULL,
    private_threshold smallint NOT NULL,
    readonly_override smallint NOT NULL,
    owner_edit_threshold smallint DEFAULT 55 NOT NULL,
    other_edit_threshold smallint DEFAULT 55 NOT NULL,
    owner_visibility_threshold smallint DEFAULT 40 NOT NULL,
    visibility_threshold smallint DEFAULT 40 NOT NULL,
    owner_delete_threshold smallint DEFAULT 55 NOT NULL,
    delete_threshold smallint DEFAULT 55 NOT NULL,
    revision_view_threshold smallint DEFAULT 55 NOT NULL,
    CONSTRAINT issue_rehearsal_note_policy_add_threshold_check CHECK ((add_threshold = ANY (ARRAY[10, 25, 40, 55, 70]))),
    CONSTRAINT issue_rehearsal_note_policy_delete_threshold_check CHECK ((delete_threshold = ANY (ARRAY[10, 25, 40, 55, 70]))),
    CONSTRAINT issue_rehearsal_note_policy_other_edit_threshold_check CHECK ((other_edit_threshold = ANY (ARRAY[10, 25, 40, 55, 70]))),
    CONSTRAINT issue_rehearsal_note_policy_owner_delete_threshold_check CHECK ((owner_delete_threshold = ANY (ARRAY[10, 25, 40, 55, 70]))),
    CONSTRAINT issue_rehearsal_note_policy_owner_edit_threshold_check CHECK ((owner_edit_threshold = ANY (ARRAY[10, 25, 40, 55, 70]))),
    CONSTRAINT issue_rehearsal_note_policy_owner_visibility_threshold_check CHECK ((owner_visibility_threshold = ANY (ARRAY[10, 25, 40, 55, 70]))),
    CONSTRAINT issue_rehearsal_note_policy_private_threshold_check CHECK ((private_threshold = ANY (ARRAY[10, 25, 40, 55, 70]))),
    CONSTRAINT issue_rehearsal_note_policy_readonly_override_check CHECK ((readonly_override = ANY (ARRAY[10, 25, 40, 55, 70]))),
    CONSTRAINT issue_rehearsal_note_policy_revision_view_threshold_check CHECK ((revision_view_threshold = ANY (ARRAY[10, 25, 40, 55, 70]))),
    CONSTRAINT issue_rehearsal_note_policy_visibility_threshold_check CHECK ((visibility_threshold = ANY (ARRAY[10, 25, 40, 55, 70])))
);


--
-- Name: issue_rehearsal_note_receipts; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_note_receipts (
    actor_id text NOT NULL,
    issue_id uuid NOT NULL,
    submission_key text NOT NULL,
    fingerprint bytea NOT NULL,
    note_id uuid NOT NULL,
    CONSTRAINT issue_rehearsal_note_receipts_actor_id_check CHECK ((btrim(actor_id) <> ''::text)),
    CONSTRAINT issue_rehearsal_note_receipts_fingerprint_check CHECK ((octet_length(fingerprint) = 32)),
    CONSTRAINT issue_rehearsal_note_receipts_submission_key_check CHECK (((char_length(submission_key) >= 1) AND (char_length(submission_key) <= 128)))
);


--
-- Name: issue_rehearsal_note_revisions; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_note_revisions (
    note_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    version bigint NOT NULL,
    actor_id text NOT NULL,
    previous_body text NOT NULL,
    body text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT issue_rehearsal_note_revisions_actor_id_check CHECK ((btrim(actor_id) <> ''::text)),
    CONSTRAINT issue_rehearsal_note_revisions_check CHECK ((body <> previous_body)),
    CONSTRAINT issue_rehearsal_note_revisions_version_check CHECK ((version > 1))
);


--
-- Name: issue_rehearsal_note_visibility; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_note_visibility (
    note_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    version bigint NOT NULL,
    actor_id text NOT NULL,
    previous_visibility text NOT NULL,
    visibility text NOT NULL,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT issue_rehearsal_note_visibility_actor_id_check CHECK ((btrim(actor_id) <> ''::text)),
    CONSTRAINT issue_rehearsal_note_visibility_check CHECK (((visibility = ANY (ARRAY['public'::text, 'private'::text])) AND (visibility <> previous_visibility))),
    CONSTRAINT issue_rehearsal_note_visibility_previous_visibility_check CHECK ((previous_visibility = ANY (ARRAY['public'::text, 'private'::text]))),
    CONSTRAINT issue_rehearsal_note_visibility_version_check CHECK ((version > 1))
);


--
-- Name: issue_rehearsal_relationship_history; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_relationship_history (
    id bigint NOT NULL,
    relationship_id uuid NOT NULL,
    issue_id uuid NOT NULL,
    peer_issue_id uuid NOT NULL,
    actor_id text NOT NULL,
    action text NOT NULL,
    previous_kind integer,
    next_kind integer,
    created_at timestamp with time zone NOT NULL,
    CONSTRAINT issue_rehearsal_relationship_history_action_check CHECK ((action = ANY (ARRAY['add'::text, 'replace'::text, 'remove'::text]))),
    CONSTRAINT issue_rehearsal_relationship_history_actor_id_check CHECK ((btrim(actor_id) <> ''::text)),
    CONSTRAINT issue_rehearsal_relationship_history_check CHECK ((issue_id <> peer_issue_id)),
    CONSTRAINT issue_rehearsal_relationship_history_check1 CHECK ((((action = 'add'::text) AND (previous_kind IS NULL) AND (next_kind IS NOT NULL)) OR ((action = 'replace'::text) AND (previous_kind IS NOT NULL) AND (next_kind IS NOT NULL) AND (previous_kind <> next_kind)) OR ((action = 'remove'::text) AND (previous_kind IS NOT NULL) AND (next_kind IS NULL)))),
    CONSTRAINT issue_rehearsal_relationship_history_next_kind_check CHECK (((next_kind >= 0) AND (next_kind <= 4))),
    CONSTRAINT issue_rehearsal_relationship_history_previous_kind_check CHECK (((previous_kind >= 0) AND (previous_kind <= 4)))
);


--
-- Name: issue_rehearsal_relationship_history_id_seq; Type: SEQUENCE; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE __DEMO_SCHEMA__.issue_rehearsal_relationship_history ALTER COLUMN id ADD GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME __DEMO_SCHEMA__.issue_rehearsal_relationship_history_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1
);


--
-- Name: issue_rehearsal_relationship_policy; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_relationship_policy (
    project_id uuid NOT NULL,
    write_threshold smallint DEFAULT 40 NOT NULL,
    readonly_override smallint DEFAULT 70 NOT NULL,
    CONSTRAINT issue_rehearsal_relationship_policy_readonly_override_check CHECK ((readonly_override = ANY (ARRAY[10, 25, 40, 55, 70]))),
    CONSTRAINT issue_rehearsal_relationship_policy_write_threshold_check CHECK ((write_threshold = ANY (ARRAY[10, 25, 40, 55, 70])))
);


--
-- Name: issue_rehearsal_source_actors; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_source_actors (
    source_instance text NOT NULL,
    legacy_actor_id integer NOT NULL,
    actor_id text NOT NULL
);


--
-- Name: issue_rehearsal_source_attachments; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_source_attachments (
    source_instance text NOT NULL,
    source_entity text NOT NULL,
    source_file_id integer NOT NULL,
    attachment_id uuid NOT NULL,
    CONSTRAINT issue_rehearsal_source_attachments_source_entity_check CHECK ((btrim(source_entity) <> ''::text)),
    CONSTRAINT issue_rehearsal_source_attachments_source_file_id_check CHECK ((source_file_id > 0)),
    CONSTRAINT issue_rehearsal_source_attachments_source_instance_check CHECK ((btrim(source_instance) <> ''::text))
);


--
-- Name: issue_rehearsal_source_events; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_source_events (
    source_instance text NOT NULL,
    source_event_id integer NOT NULL,
    issue_id uuid NOT NULL,
    history_id bigint NOT NULL
);


--
-- Name: issue_rehearsal_source_notes; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_source_notes (
    source_instance text NOT NULL,
    source_note_id integer NOT NULL,
    note_id uuid NOT NULL,
    CONSTRAINT issue_rehearsal_source_notes_source_instance_check CHECK ((btrim(source_instance) <> ''::text)),
    CONSTRAINT issue_rehearsal_source_notes_source_note_id_check CHECK ((source_note_id > 0))
);


--
-- Name: issue_rehearsal_text_profiles; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_rehearsal_text_profiles (
    project_id uuid NOT NULL,
    markdown boolean NOT NULL,
    auto_links boolean NOT NULL,
    issue_links boolean NOT NULL
);


--
-- Name: issue_relationships; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_relationships (
    source_issue_id uuid NOT NULL,
    target_issue_id uuid NOT NULL,
    relationship_type integer NOT NULL,
    relationship_id uuid DEFAULT gen_random_uuid() NOT NULL,
    relationship_version bigint DEFAULT 1 NOT NULL,
    CONSTRAINT fixture_relationship_kind CHECK (((relationship_type >= 0) AND (relationship_type <= 4))),
    CONSTRAINT fixture_relationship_order CHECK ((source_issue_id < target_issue_id)),
    CONSTRAINT fixture_relationship_version CHECK ((relationship_version > 0)),
    CONSTRAINT issue_relationships_check CHECK ((source_issue_id <> target_issue_id))
);


--
-- Name: issue_submission_receipts; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_submission_receipts (
    actor_id text NOT NULL,
    project_id uuid NOT NULL,
    submission_key text NOT NULL,
    fingerprint bytea NOT NULL,
    issue_id uuid NOT NULL
);


--
-- Name: issue_tag_links; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_tag_links (
    issue_id uuid NOT NULL,
    legacy_tag_id integer NOT NULL
);


--
-- Name: issue_tags; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issue_tags (
    legacy_tag_id integer NOT NULL,
    name text NOT NULL,
    CONSTRAINT issue_tags_legacy_tag_id_check CHECK ((legacy_tag_id > 0))
);


--
-- Name: issues; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.issues (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    project_id uuid NOT NULL,
    category_id uuid NOT NULL,
    reporter_id text NOT NULL,
    summary text NOT NULL,
    description text NOT NULL,
    steps text NOT NULL,
    additional_information text NOT NULL,
    status text NOT NULL,
    resolution text NOT NULL,
    visibility text NOT NULL,
    assignee_id text,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    sticky boolean DEFAULT false NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    legacy_issue_id integer,
    severity integer DEFAULT 50 NOT NULL,
    priority integer DEFAULT 30 NOT NULL,
    projection integer DEFAULT 10 NOT NULL,
    reproducibility integer DEFAULT 10 NOT NULL,
    legacy_status integer,
    legacy_resolution integer,
    build text DEFAULT ''::text NOT NULL,
    version text DEFAULT ''::text NOT NULL,
    fixed_in_version text DEFAULT ''::text NOT NULL,
    target_version text DEFAULT ''::text NOT NULL,
    profile_id integer,
    platform text DEFAULT ''::text NOT NULL,
    os text DEFAULT ''::text NOT NULL,
    os_build text DEFAULT ''::text NOT NULL,
    CONSTRAINT issues_legacy_issue_id_check CHECK ((legacy_issue_id > 0))
);


--
-- Name: legacy_actor_aliases; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.legacy_actor_aliases (
    legacy_actor_id integer NOT NULL,
    actor_id text NOT NULL,
    CONSTRAINT legacy_actor_aliases_legacy_actor_id_check CHECK ((legacy_actor_id > 0))
);


--
-- Name: project_actor_roles; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.project_actor_roles (
    actor_id text NOT NULL,
    role_level smallint NOT NULL
);


--
-- Name: project_categories; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.project_categories (
    id uuid NOT NULL,
    project_id uuid NOT NULL,
    name text NOT NULL,
    enabled boolean NOT NULL,
    default_handler_id text
);


--
-- Name: project_issue_read_policies; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.project_issue_read_policies (
    project_id uuid NOT NULL,
    read_threshold smallint,
    private_threshold smallint,
    limited_threshold smallint,
    limited_mode text
);


--
-- Name: project_members; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.project_members (
    project_id uuid NOT NULL,
    actor_id text NOT NULL,
    role_level smallint
);


--
-- Name: projects; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.projects (
    id uuid NOT NULL,
    name text NOT NULL,
    enabled boolean NOT NULL,
    is_public boolean NOT NULL,
    initial_status text,
    initial_resolution text,
    initial_visibility text,
    legacy_project_id integer,
    parent_project_id uuid,
    CONSTRAINT project_is_not_its_parent CHECK ((id <> parent_project_id)),
    CONSTRAINT project_reporting_defaults CHECK ((((initial_status IS NULL) AND (initial_resolution IS NULL) AND (initial_visibility IS NULL)) OR ((NULLIF(initial_status, ''::text) IS NOT NULL) AND (NULLIF(initial_resolution, ''::text) IS NOT NULL) AND (NULLIF(initial_visibility, ''::text) IS NOT NULL)))),
    CONSTRAINT projects_legacy_project_id_check CHECK ((legacy_project_id > 0))
);


--
-- Name: report_rehearsal_preferences; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.report_rehearsal_preferences (
    actor_id text NOT NULL,
    project_id uuid NOT NULL,
    CONSTRAINT report_rehearsal_preferences_actor_id_check CHECK ((btrim(actor_id) <> ''::text))
);


--
-- Name: report_rehearsal_project_parents; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.report_rehearsal_project_parents (
    project_id uuid NOT NULL,
    parent_id uuid NOT NULL,
    CONSTRAINT report_rehearsal_project_parents_check CHECK ((project_id <> parent_id))
);


--
-- Name: reporting_queue_settings; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.reporting_queue_settings (
    actor_id text NOT NULL,
    project_id uuid,
    columns text[] DEFAULT ARRAY['id'::text, 'summary'::text, 'project'::text, 'status'::text] NOT NULL,
    sticky_enabled boolean DEFAULT false NOT NULL,
    refresh_minutes integer DEFAULT 0 NOT NULL,
    CONSTRAINT reporting_queue_settings_refresh_minutes_check CHECK ((refresh_minutes >= 0))
);


--
-- Name: triage_rehearsal_decisions; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.triage_rehearsal_decisions (
    run_id uuid NOT NULL,
    actor_id text NOT NULL,
    original_issue_id uuid NOT NULL,
    original_revision text NOT NULL,
    choice text NOT NULL,
    relationship_id uuid,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    CONSTRAINT triage_rehearsal_decisions_actor_id_check CHECK ((btrim(actor_id) <> ''::text)),
    CONSTRAINT triage_rehearsal_decisions_check CHECK (((choice = 'apply'::text) = (relationship_id IS NOT NULL))),
    CONSTRAINT triage_rehearsal_decisions_choice_check CHECK ((choice = ANY (ARRAY['apply'::text, 'dismiss'::text]))),
    CONSTRAINT triage_rehearsal_decisions_original_revision_check CHECK ((original_revision ~ '^[0-9a-f]{64}$'::text))
);


--
-- Name: triage_rehearsal_projects; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.triage_rehearsal_projects (
    project_id uuid NOT NULL,
    enabled boolean DEFAULT false NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    CONSTRAINT triage_rehearsal_projects_version_check CHECK ((version > 0))
);


--
-- Name: triage_rehearsal_runs; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.triage_rehearsal_runs (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    actor_id text NOT NULL,
    project_id uuid NOT NULL,
    source_issue_id uuid NOT NULL,
    source_revision text NOT NULL,
    request_key text NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    policy_version bigint NOT NULL,
    generation bigint DEFAULT 0 NOT NULL,
    lease_until timestamp with time zone,
    expires_at timestamp with time zone DEFAULT (clock_timestamp() + '00:05:00'::interval) NOT NULL,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    original_issue_id uuid,
    original_revision text,
    reason text DEFAULT ''::text NOT NULL,
    action_id uuid DEFAULT gen_random_uuid() NOT NULL,
    CONSTRAINT triage_rehearsal_runs_actor_id_check CHECK ((btrim(actor_id) <> ''::text)),
    CONSTRAINT triage_rehearsal_runs_check CHECK (((status = 'working'::text) = (lease_until IS NOT NULL))),
    CONSTRAINT triage_rehearsal_runs_check1 CHECK (((status <> 'working'::text) OR (generation > 0))),
    CONSTRAINT triage_rehearsal_runs_check2 CHECK (((status <> 'pending'::text) OR (generation = 0))),
    CONSTRAINT triage_rehearsal_runs_check3 CHECK ((((status = 'proposal'::text) AND (original_issue_id IS NOT NULL) AND (original_issue_id <> source_issue_id) AND (original_revision IS NOT NULL) AND (reason = 'similar_failure'::text)) OR ((status <> 'proposal'::text) AND (original_issue_id IS NULL) AND (original_revision IS NULL) AND (reason = ''::text)))),
    CONSTRAINT triage_rehearsal_runs_generation_check CHECK (((generation >= 0) AND (generation <= 3))),
    CONSTRAINT triage_rehearsal_runs_original_revision_check CHECK ((original_revision ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT triage_rehearsal_runs_policy_version_check CHECK ((policy_version > 0)),
    CONSTRAINT triage_rehearsal_runs_request_key_check CHECK ((request_key ~ '^[A-Za-z0-9_.-]{1,128}$'::text)),
    CONSTRAINT triage_rehearsal_runs_source_revision_check CHECK ((source_revision ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT triage_rehearsal_runs_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'working'::text, 'proposal'::text, 'no_match'::text, 'failed'::text, 'stale'::text])))
);


--
-- Name: workspace_filter_policies; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.workspace_filter_policies (
    scope text NOT NULL,
    persistent_threshold smallint DEFAULT 25 NOT NULL,
    named_threshold smallint DEFAULT 25 NOT NULL,
    summary_threshold smallint DEFAULT 70 NOT NULL,
    private_note_threshold smallint DEFAULT 55 NOT NULL,
    handler_threshold smallint DEFAULT 25 NOT NULL,
    monitor_threshold smallint DEFAULT 25 NOT NULL,
    tag_threshold smallint DEFAULT 25 NOT NULL,
    CONSTRAINT workspace_filter_policies_scope_check CHECK (((scope = ''::text) OR (scope = lower(((NULLIF(scope, ''::text))::uuid)::text))))
);


--
-- Name: workspace_named_filters; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.workspace_named_filters (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    owner_id text NOT NULL,
    scope text NOT NULL,
    name text NOT NULL,
    is_public boolean NOT NULL,
    filter jsonb NOT NULL,
    CONSTRAINT workspace_named_filters_scope_check CHECK (((scope = ''::text) OR (scope = lower(((NULLIF(scope, ''::text))::uuid)::text))))
);


--
-- Name: workspace_working_filters; Type: TABLE; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TABLE __DEMO_SCHEMA__.workspace_working_filters (
    actor_id text NOT NULL,
    scope text NOT NULL,
    filter jsonb NOT NULL,
    CONSTRAINT workspace_working_filters_scope_check CHECK (((scope = ''::text) OR (scope = lower(((NULLIF(scope, ''::text))::uuid)::text))))
);


--
-- Data for Name: issue_custom_filter_fields; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_custom_filter_values; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_history; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.issue_history (id, issue_id, actor_id, event_type, created_at) OVERRIDING SYSTEM VALUE VALUES
	(1, '402a653f-6881-527c-82f6-a4cb3d977bf7', 'fixture-pilot', 'issue_created', '2025-01-01 00:00:00+00'),
	(2, 'aeffd98c-a6f4-53ae-8c74-599d5e03ea11', 'legacy-fixture-manager', 'issue_created', '2025-01-01 00:01:40+00'),
	(3, 'b72cd0b3-0b6e-5f04-a51d-a0d69206e115', 'legacy-fixture-inactive-7403', 'issue_created', '2025-01-01 00:00:02+00'),
	(4, 'b72cd0b3-0b6e-5f04-a51d-a0d69206e115', 'legacy-fixture-archived-7499', 'status_changed', '2025-01-01 00:01:02+00'),
	(5, 'b72cd0b3-0b6e-5f04-a51d-a0d69206e115', 'legacy-fixture-manager', 'resolution_changed', '2025-01-01 00:01:02+00');


--
-- Data for Name: issue_monitors; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_notes; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.issue_notes (id, issue_id, legacy_note_id, author_id, note, visibility, created_at, updated_at, note_version) VALUES
	('29c8cd96-af88-55cf-bc8e-fd4f9815a062', '402a653f-6881-527c-82f6-a4cb3d977bf7', 7711, 'fixture-pilot', 'Public synthetic note', 'public', '2025-01-01 00:01:00+00', '2025-01-01 00:01:00+00', 1),
	('443eab6b-fadf-5bf0-bb56-1fb2ec4e8735', 'b72cd0b3-0b6e-5f04-a51d-a0d69206e115', 7712, 'legacy-fixture-manager', 'Private synthetic note', 'private', '2025-01-01 00:01:02+00', '2025-01-01 00:01:10+00', 1),
	('39be5e1c-1d52-5e6a-a252-11e1b8a38144', '402a653f-6881-527c-82f6-a4cb3d977bf7', 7713, 'legacy-fixture-manager', 'Synthetic imported private search marker', 'private', '2025-01-01 00:01:00+00', '2025-01-01 00:01:20+00', 1);


--
-- Data for Name: issue_rehearsal_actor_labels; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.issue_rehearsal_actor_labels (actor_id, label, kind) VALUES
	('legacy-fixture-inactive-7403', 'inventory_inactive', 'inactive'),
	('legacy-fixture-archived-7499', 'Former project member', 'archived');


--
-- Data for Name: issue_rehearsal_attachment_activity; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_rehearsal_attachment_policy; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.issue_rehearsal_attachment_policy (project_id, enabled, upload_threshold, allow_reporter_upload, max_bytes, max_files, delete_threshold, allow_owner_delete) VALUES
	('c26ffd0e-222c-57e3-a066-d380ca8297b8', true, 55, true, 1048576, 2, 55, false);


--
-- Data for Name: issue_rehearsal_attachment_receipts; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_rehearsal_attachment_removals; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_rehearsal_attachments; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.issue_rehearsal_attachments (id, issue_id, note_id, author_id, filename, content_type, content, byte_count, created_at) VALUES
	('39ea5d7d-51fc-53a8-a461-15ee6b05d12e', '402a653f-6881-527c-82f6-a4cb3d977bf7', NULL, 'fixture-pilot', 'joined-public-issue.txt', 'text/plain', '\x4a6f696e65642066697874757265207075626c6963206973737565206174746163686d656e740a', 39, '2025-01-01 00:01:40+00'),
	('5fbae394-d482-5b8d-96e7-0e18ea789ea0', 'b72cd0b3-0b6e-5f04-a51d-a0d69206e115', '443eab6b-fadf-5bf0-bb56-1fb2ec4e8735', 'legacy-fixture-manager', 'joined-private-note.png', 'image/png', '\x89504e470d0a1a0a0000000d4948445200000001000000010804000000b51c0c020000000b4944415478da63fcff1f0002eb01f58f48f5fa0000000049454e44ae426082', 68, '2025-01-01 00:01:40+00'),
	('aecdcca2-b75b-5e29-b1ff-743a28d24d68', '402a653f-6881-527c-82f6-a4cb3d977bf7', '39be5e1c-1d52-5e6a-a252-11e1b8a38144', 'legacy-fixture-manager', 'joined-private-public-note.txt', 'text/plain', '\x4a6f696e656420666978747572652070726976617465206e6f7465206f6e207075626c69632069737375650a', 44, '2025-01-01 00:01:41+00');


--
-- Data for Name: issue_rehearsal_note_activity; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_rehearsal_note_deletions; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_rehearsal_note_policy; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.issue_rehearsal_note_policy (project_id, add_threshold, private_threshold, readonly_override, owner_edit_threshold, other_edit_threshold, owner_visibility_threshold, visibility_threshold, owner_delete_threshold, delete_threshold, revision_view_threshold) VALUES
	('c26ffd0e-222c-57e3-a066-d380ca8297b8', 25, 25, 70, 55, 55, 40, 40, 55, 55, 55);


--
-- Data for Name: issue_rehearsal_note_receipts; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_rehearsal_note_revisions; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_rehearsal_note_visibility; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_rehearsal_relationship_history; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_rehearsal_relationship_policy; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_rehearsal_source_actors; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.issue_rehearsal_source_actors (source_instance, legacy_actor_id, actor_id) VALUES
	('synthetic-mantis-inventory', 7403, 'legacy-fixture-inactive-7403'),
	('synthetic-mantis-inventory', 7499, 'legacy-fixture-archived-7499');


--
-- Data for Name: issue_rehearsal_source_attachments; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.issue_rehearsal_source_attachments (source_instance, source_entity, source_file_id, attachment_id) VALUES
	('synthetic-mantis-inventory', 'bug_file', 7811, '39ea5d7d-51fc-53a8-a461-15ee6b05d12e'),
	('synthetic-mantis-inventory', 'bug_file', 7812, '5fbae394-d482-5b8d-96e7-0e18ea789ea0'),
	('synthetic-mantis-inventory', 'bug_file', 7813, 'aecdcca2-b75b-5e29-b1ff-743a28d24d68');


--
-- Data for Name: issue_rehearsal_source_events; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.issue_rehearsal_source_events (source_instance, source_event_id, issue_id, history_id) VALUES
	('synthetic-mantis-inventory', 7822, 'b72cd0b3-0b6e-5f04-a51d-a0d69206e115', 3),
	('synthetic-mantis-inventory', 7823, 'b72cd0b3-0b6e-5f04-a51d-a0d69206e115', 4),
	('synthetic-mantis-inventory', 7824, 'b72cd0b3-0b6e-5f04-a51d-a0d69206e115', 5);


--
-- Data for Name: issue_rehearsal_source_notes; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.issue_rehearsal_source_notes (source_instance, source_note_id, note_id) VALUES
	('synthetic-mantis-inventory', 7711, '29c8cd96-af88-55cf-bc8e-fd4f9815a062'),
	('synthetic-mantis-inventory', 7712, '443eab6b-fadf-5bf0-bb56-1fb2ec4e8735'),
	('synthetic-mantis-inventory', 7713, '39be5e1c-1d52-5e6a-a252-11e1b8a38144');


--
-- Data for Name: issue_rehearsal_text_profiles; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.issue_rehearsal_text_profiles (project_id, markdown, auto_links, issue_links) VALUES
	('c26ffd0e-222c-57e3-a066-d380ca8297b8', true, true, true);


--
-- Data for Name: issue_relationships; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_submission_receipts; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_tag_links; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issue_tags; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: issues; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.issues (id, project_id, category_id, reporter_id, summary, description, steps, additional_information, status, resolution, visibility, assignee_id, created_at, sticky, updated_at, legacy_issue_id, severity, priority, projection, reproducibility, legacy_status, legacy_resolution, build, version, fixed_in_version, target_version, profile_id, platform, os, os_build) VALUES
	('402a653f-6881-527c-82f6-a4cb3d977bf7', 'c26ffd0e-222c-57e3-a066-d380ca8297b8', '6c5d1fe4-7c7e-5362-95e7-0a4faa4b784b', 'fixture-pilot', 'Synthetic public issue', 'Synthetic body with Unicode café', 'First step
Second step', '', 'new', 'open', 'public', NULL, '2025-01-01 00:00:00+00', false, '2025-01-01 00:01:00+00', 7601, 50, 30, 10, 10, 10, 10, '', '', '', '', NULL, '', '', ''),
	('aeffd98c-a6f4-53ae-8c74-599d5e03ea11', 'd1786f52-b90d-583a-9801-78ebfaeac58b', '9faf4dee-3605-5708-a521-63cd88169aa8', 'legacy-fixture-manager', 'Synthetic private import issue', 'Synthetic authorized private report', 'First step
Second step', 'Visible only in the private project', 'new', 'open', 'private', NULL, '2025-01-01 00:01:40+00', false, '2025-01-01 00:01:41+00', 7603, 50, 30, 10, 10, 10, 10, '', '', '', '', NULL, '', '', ''),
	('b72cd0b3-0b6e-5f04-a51d-a0d69206e115', 'd1786f52-b90d-583a-9801-78ebfaeac58b', '9faf4dee-3605-5708-a521-63cd88169aa8', 'legacy-fixture-inactive-7403', 'Synthetic private issue', 'Synthetic restricted body', '', 'A separately selected field', 'resolved', 'fixed', 'private', 'legacy-fixture-manager', '2025-01-01 00:00:02+00', false, '2025-01-01 00:01:02+00', 7602, 50, 30, 10, 10, 80, 20, '', '', 'Prior milestone', '', NULL, '', '', ''),
	('06000000-0000-4000-8000-000000000221', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', '22222222-2222-4222-8222-222222222222', 'fixture-pilot', 'Search queue reload shows a duplicate row', 'Nightly search queue reload shows a duplicate row', '', '', 'new', 'open', 'public', NULL, '2021-01-01 00:00:00+00', false, '2021-01-01 00:00:00+00', 6621, 50, 30, 10, 10, NULL, NULL, '', '', '', '', NULL, '', '', ''),
	('06000000-0000-4000-8000-000000000223', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', '22222222-2222-4222-8222-222222222222', 'fixture-pilot', 'Calendar alignment drifts', 'Offset misaligns a date column', '', '', 'new', 'open', 'public', NULL, '2021-01-01 00:00:00+00', false, '2021-01-01 00:00:00+00', 6623, 50, 30, 10, 10, NULL, NULL, '', '', '', '', NULL, '', '', ''),
	('06000000-0000-4000-8000-000000000222', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', '22222222-2222-4222-8222-222222222222', 'triage-second-maintainer', 'Duplicate row on nightly search queue reload', 'Nightly search queue reload shows a duplicate row', '', '', 'resolved', 'open', 'public', NULL, '2021-01-01 00:00:00+00', false, '2021-01-01 00:00:00+00', 6622, 50, 30, 10, 10, NULL, NULL, '', '', '', '', NULL, '', '', '');


--
-- Data for Name: legacy_actor_aliases; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.legacy_actor_aliases (legacy_actor_id, actor_id) VALUES
	(7401, 'fixture-pilot'),
	(7402, 'legacy-fixture-manager');


--
-- Data for Name: project_actor_roles; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.project_actor_roles (actor_id, role_level) VALUES
	('legacy-fixture-manager', 70),
	('migration-note-outsider', 25),
	('fixture-visibility-reviewer', 55),
	('triage-maintainer', 55),
	('triage-second-maintainer', 55),
	('fixture-pilot', 25);


--
-- Data for Name: project_categories; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.project_categories (id, project_id, name, enabled, default_handler_id) VALUES
	('22222222-2222-4222-8222-222222222222', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', 'General', true, NULL),
	('6c5d1fe4-7c7e-5362-95e7-0a4faa4b784b', 'c26ffd0e-222c-57e3-a066-d380ca8297b8', 'Synthetic public category', true, NULL),
	('9faf4dee-3605-5708-a521-63cd88169aa8', 'd1786f52-b90d-583a-9801-78ebfaeac58b', 'Synthetic private category', true, NULL),
	('06000000-0000-4000-8000-000000000312', '06000000-0000-4000-8000-000000000311', 'Child category', true, NULL),
	('06000000-0000-4000-8000-000000000313', '11111111-1111-4111-8111-111111111111', 'Other category', true, NULL);


--
-- Data for Name: project_issue_read_policies; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.project_issue_read_policies (project_id, read_threshold, private_threshold, limited_threshold, limited_mode) VALUES
	('d1786f52-b90d-583a-9801-78ebfaeac58b', 10, 55, 0, 'none'),
	('aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', 10, 70, 0, 'none');


--
-- Data for Name: project_members; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.project_members (project_id, actor_id, role_level) VALUES
	('d1786f52-b90d-583a-9801-78ebfaeac58b', 'legacy-fixture-manager', 70),
	('d1786f52-b90d-583a-9801-78ebfaeac58b', 'fixture-pilot', 40),
	('11111111-1111-4111-8111-111111111111', 'fixture-pilot', NULL);


--
-- Data for Name: projects; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.projects (id, name, enabled, is_public, initial_status, initial_resolution, initial_visibility, legacy_project_id, parent_project_id) VALUES
	('11111111-1111-4111-8111-111111111111', 'Private Intake', true, false, 'triage', 'unresolved', 'private', NULL, NULL),
	('aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', 'Public Intake', true, true, 'new', 'open', 'public', NULL, NULL),
	('c26ffd0e-222c-57e3-a066-d380ca8297b8', 'Synthetic public project', true, true, 'new', 'open', 'public', 751, NULL),
	('d1786f52-b90d-583a-9801-78ebfaeac58b', 'Synthetic private project', true, false, 'new', 'open', 'private', 752, NULL),
	('06000000-0000-4000-8000-000000000311', 'Child project', true, true, 'new', 'open', 'public', NULL, NULL);


--
-- Data for Name: report_rehearsal_preferences; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: report_rehearsal_project_parents; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.report_rehearsal_project_parents (project_id, parent_id) VALUES
	('06000000-0000-4000-8000-000000000311', 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa');


--
-- Data for Name: reporting_queue_settings; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: triage_rehearsal_decisions; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: triage_rehearsal_projects; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--

INSERT INTO __DEMO_SCHEMA__.triage_rehearsal_projects (project_id, enabled, version) VALUES
	('aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', true, 2);


--
-- Data for Name: triage_rehearsal_runs; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: workspace_filter_policies; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: workspace_named_filters; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Data for Name: workspace_working_filters; Type: TABLE DATA; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Name: issue_history_id_seq; Type: SEQUENCE SET; Schema: __DEMO_SCHEMA__; Owner: -
--

SELECT pg_catalog.setval('__DEMO_SCHEMA__.issue_history_id_seq', 5, true);


--
-- Name: issue_rehearsal_relationship_history_id_seq; Type: SEQUENCE SET; Schema: __DEMO_SCHEMA__; Owner: -
--

SELECT pg_catalog.setval('__DEMO_SCHEMA__.issue_rehearsal_relationship_history_id_seq', 1, false);


--
-- Name: issue_notes fixture_note_parent_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_notes
    ADD CONSTRAINT fixture_note_parent_key UNIQUE (issue_id, id);


--
-- Name: issue_relationships fixture_relationship_id; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_relationships
    ADD CONSTRAINT fixture_relationship_id UNIQUE (relationship_id);


--
-- Name: issue_relationships fixture_relationship_pair; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_relationships
    ADD CONSTRAINT fixture_relationship_pair UNIQUE (source_issue_id, target_issue_id);


--
-- Name: issue_custom_filter_fields issue_custom_filter_fields_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_custom_filter_fields
    ADD CONSTRAINT issue_custom_filter_fields_pkey PRIMARY KEY (project_id, legacy_field_id);


--
-- Name: issue_custom_filter_values issue_custom_filter_values_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_custom_filter_values
    ADD CONSTRAINT issue_custom_filter_values_pkey PRIMARY KEY (issue_id, legacy_field_id);


--
-- Name: issue_history issue_history_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_history
    ADD CONSTRAINT issue_history_pkey PRIMARY KEY (id);


--
-- Name: issue_monitors issue_monitors_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_monitors
    ADD CONSTRAINT issue_monitors_pkey PRIMARY KEY (issue_id, actor_id);


--
-- Name: issue_notes issue_notes_legacy_note_id_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_notes
    ADD CONSTRAINT issue_notes_legacy_note_id_key UNIQUE (legacy_note_id);


--
-- Name: issue_notes issue_notes_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_notes
    ADD CONSTRAINT issue_notes_pkey PRIMARY KEY (id);


--
-- Name: issue_rehearsal_actor_labels issue_rehearsal_actor_labels_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_actor_labels
    ADD CONSTRAINT issue_rehearsal_actor_labels_pkey PRIMARY KEY (actor_id);


--
-- Name: issue_rehearsal_attachment_activity issue_rehearsal_attachment_activity_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachment_activity
    ADD CONSTRAINT issue_rehearsal_attachment_activity_pkey PRIMARY KEY (attachment_id);


--
-- Name: issue_rehearsal_attachment_policy issue_rehearsal_attachment_policy_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachment_policy
    ADD CONSTRAINT issue_rehearsal_attachment_policy_pkey PRIMARY KEY (project_id);


--
-- Name: issue_rehearsal_attachment_removals issue_rehearsal_attachment_re_source_instance_source_entity_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachment_removals
    ADD CONSTRAINT issue_rehearsal_attachment_re_source_instance_source_entity_key UNIQUE (source_instance, source_entity, source_file_id);


--
-- Name: issue_rehearsal_attachment_receipts issue_rehearsal_attachment_receipts_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachment_receipts
    ADD CONSTRAINT issue_rehearsal_attachment_receipts_pkey PRIMARY KEY (actor_id, issue_id, note_scope, submission_key);


--
-- Name: issue_rehearsal_attachment_removals issue_rehearsal_attachment_removals_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachment_removals
    ADD CONSTRAINT issue_rehearsal_attachment_removals_pkey PRIMARY KEY (attachment_id);


--
-- Name: issue_rehearsal_attachments issue_rehearsal_attachments_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachments
    ADD CONSTRAINT issue_rehearsal_attachments_pkey PRIMARY KEY (id);


--
-- Name: issue_rehearsal_note_activity issue_rehearsal_note_activity_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_activity
    ADD CONSTRAINT issue_rehearsal_note_activity_pkey PRIMARY KEY (note_id);


--
-- Name: issue_rehearsal_note_deletions issue_rehearsal_note_deletions_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_deletions
    ADD CONSTRAINT issue_rehearsal_note_deletions_pkey PRIMARY KEY (note_id);


--
-- Name: issue_rehearsal_note_policy issue_rehearsal_note_policy_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_policy
    ADD CONSTRAINT issue_rehearsal_note_policy_pkey PRIMARY KEY (project_id);


--
-- Name: issue_rehearsal_note_receipts issue_rehearsal_note_receipts_note_id_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_receipts
    ADD CONSTRAINT issue_rehearsal_note_receipts_note_id_key UNIQUE (note_id);


--
-- Name: issue_rehearsal_note_receipts issue_rehearsal_note_receipts_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_receipts
    ADD CONSTRAINT issue_rehearsal_note_receipts_pkey PRIMARY KEY (actor_id, issue_id, submission_key);


--
-- Name: issue_rehearsal_note_revisions issue_rehearsal_note_revisions_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_revisions
    ADD CONSTRAINT issue_rehearsal_note_revisions_pkey PRIMARY KEY (note_id, version);


--
-- Name: issue_rehearsal_note_visibility issue_rehearsal_note_visibility_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_visibility
    ADD CONSTRAINT issue_rehearsal_note_visibility_pkey PRIMARY KEY (note_id, version);


--
-- Name: issue_rehearsal_relationship_history issue_rehearsal_relationship_history_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_relationship_history
    ADD CONSTRAINT issue_rehearsal_relationship_history_pkey PRIMARY KEY (id);


--
-- Name: issue_rehearsal_relationship_policy issue_rehearsal_relationship_policy_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_relationship_policy
    ADD CONSTRAINT issue_rehearsal_relationship_policy_pkey PRIMARY KEY (project_id);


--
-- Name: issue_rehearsal_source_actors issue_rehearsal_source_actors_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_actors
    ADD CONSTRAINT issue_rehearsal_source_actors_pkey PRIMARY KEY (source_instance, legacy_actor_id);


--
-- Name: issue_rehearsal_source_actors issue_rehearsal_source_actors_source_instance_actor_id_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_actors
    ADD CONSTRAINT issue_rehearsal_source_actors_source_instance_actor_id_key UNIQUE (source_instance, actor_id);


--
-- Name: issue_rehearsal_source_attachments issue_rehearsal_source_attachments_attachment_id_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_attachments
    ADD CONSTRAINT issue_rehearsal_source_attachments_attachment_id_key UNIQUE (attachment_id);


--
-- Name: issue_rehearsal_source_attachments issue_rehearsal_source_attachments_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_attachments
    ADD CONSTRAINT issue_rehearsal_source_attachments_pkey PRIMARY KEY (source_instance, source_entity, source_file_id);


--
-- Name: issue_rehearsal_source_events issue_rehearsal_source_events_history_id_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_events
    ADD CONSTRAINT issue_rehearsal_source_events_history_id_key UNIQUE (history_id);


--
-- Name: issue_rehearsal_source_events issue_rehearsal_source_events_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_events
    ADD CONSTRAINT issue_rehearsal_source_events_pkey PRIMARY KEY (source_instance, source_event_id);


--
-- Name: issue_rehearsal_source_notes issue_rehearsal_source_notes_note_id_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_notes
    ADD CONSTRAINT issue_rehearsal_source_notes_note_id_key UNIQUE (note_id);


--
-- Name: issue_rehearsal_source_notes issue_rehearsal_source_notes_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_notes
    ADD CONSTRAINT issue_rehearsal_source_notes_pkey PRIMARY KEY (source_instance, source_note_id);


--
-- Name: issue_rehearsal_text_profiles issue_rehearsal_text_profiles_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_text_profiles
    ADD CONSTRAINT issue_rehearsal_text_profiles_pkey PRIMARY KEY (project_id);


--
-- Name: issue_relationships issue_relationships_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_relationships
    ADD CONSTRAINT issue_relationships_pkey PRIMARY KEY (source_issue_id, target_issue_id, relationship_type);


--
-- Name: issue_submission_receipts issue_submission_receipts_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_submission_receipts
    ADD CONSTRAINT issue_submission_receipts_pkey PRIMARY KEY (actor_id, project_id, submission_key);


--
-- Name: issue_tag_links issue_tag_links_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_tag_links
    ADD CONSTRAINT issue_tag_links_pkey PRIMARY KEY (issue_id, legacy_tag_id);


--
-- Name: issue_tags issue_tags_name_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_tags
    ADD CONSTRAINT issue_tags_name_key UNIQUE (name);


--
-- Name: issue_tags issue_tags_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_tags
    ADD CONSTRAINT issue_tags_pkey PRIMARY KEY (legacy_tag_id);


--
-- Name: issues issues_legacy_issue_id_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issues
    ADD CONSTRAINT issues_legacy_issue_id_key UNIQUE (legacy_issue_id);


--
-- Name: issues issues_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issues
    ADD CONSTRAINT issues_pkey PRIMARY KEY (id);


--
-- Name: legacy_actor_aliases legacy_actor_aliases_actor_id_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.legacy_actor_aliases
    ADD CONSTRAINT legacy_actor_aliases_actor_id_key UNIQUE (actor_id);


--
-- Name: legacy_actor_aliases legacy_actor_aliases_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.legacy_actor_aliases
    ADD CONSTRAINT legacy_actor_aliases_pkey PRIMARY KEY (legacy_actor_id);


--
-- Name: project_actor_roles project_actor_roles_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.project_actor_roles
    ADD CONSTRAINT project_actor_roles_pkey PRIMARY KEY (actor_id);


--
-- Name: project_categories project_categories_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.project_categories
    ADD CONSTRAINT project_categories_pkey PRIMARY KEY (id);


--
-- Name: project_issue_read_policies project_issue_read_policies_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.project_issue_read_policies
    ADD CONSTRAINT project_issue_read_policies_pkey PRIMARY KEY (project_id);


--
-- Name: project_members project_members_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.project_members
    ADD CONSTRAINT project_members_pkey PRIMARY KEY (project_id, actor_id);


--
-- Name: projects projects_legacy_project_id_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.projects
    ADD CONSTRAINT projects_legacy_project_id_key UNIQUE (legacy_project_id);


--
-- Name: projects projects_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.projects
    ADD CONSTRAINT projects_pkey PRIMARY KEY (id);


--
-- Name: report_rehearsal_preferences report_rehearsal_preferences_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.report_rehearsal_preferences
    ADD CONSTRAINT report_rehearsal_preferences_pkey PRIMARY KEY (actor_id);


--
-- Name: report_rehearsal_project_parents report_rehearsal_project_parents_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.report_rehearsal_project_parents
    ADD CONSTRAINT report_rehearsal_project_parents_pkey PRIMARY KEY (project_id);


--
-- Name: reporting_queue_settings reporting_queue_settings_actor_id_project_id_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.reporting_queue_settings
    ADD CONSTRAINT reporting_queue_settings_actor_id_project_id_key UNIQUE NULLS NOT DISTINCT (actor_id, project_id);


--
-- Name: triage_rehearsal_decisions triage_rehearsal_decisions_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.triage_rehearsal_decisions
    ADD CONSTRAINT triage_rehearsal_decisions_pkey PRIMARY KEY (run_id);


--
-- Name: triage_rehearsal_projects triage_rehearsal_projects_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.triage_rehearsal_projects
    ADD CONSTRAINT triage_rehearsal_projects_pkey PRIMARY KEY (project_id);


--
-- Name: triage_rehearsal_runs triage_rehearsal_runs_action_id_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.triage_rehearsal_runs
    ADD CONSTRAINT triage_rehearsal_runs_action_id_key UNIQUE (action_id);


--
-- Name: triage_rehearsal_runs triage_rehearsal_runs_actor_id_source_issue_id_request_key_key; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.triage_rehearsal_runs
    ADD CONSTRAINT triage_rehearsal_runs_actor_id_source_issue_id_request_key_key UNIQUE (actor_id, source_issue_id, request_key);


--
-- Name: triage_rehearsal_runs triage_rehearsal_runs_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.triage_rehearsal_runs
    ADD CONSTRAINT triage_rehearsal_runs_pkey PRIMARY KEY (id);


--
-- Name: workspace_filter_policies workspace_filter_policies_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.workspace_filter_policies
    ADD CONSTRAINT workspace_filter_policies_pkey PRIMARY KEY (scope);


--
-- Name: workspace_named_filters workspace_named_filters_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.workspace_named_filters
    ADD CONSTRAINT workspace_named_filters_pkey PRIMARY KEY (id);


--
-- Name: workspace_working_filters workspace_working_filters_pkey; Type: CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.workspace_working_filters
    ADD CONSTRAINT workspace_working_filters_pkey PRIMARY KEY (actor_id, scope);


--
-- Name: fixture_relationship_history_issue; Type: INDEX; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE INDEX fixture_relationship_history_issue ON __DEMO_SCHEMA__.issue_rehearsal_relationship_history USING btree (issue_id, id);


--
-- Name: fixture_report_parent; Type: INDEX; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE INDEX fixture_report_parent ON __DEMO_SCHEMA__.report_rehearsal_project_parents USING btree (parent_id);


--
-- Name: fixture_triage_active_project; Type: INDEX; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE INDEX fixture_triage_active_project ON __DEMO_SCHEMA__.triage_rehearsal_runs USING btree (project_id, policy_version, actor_id, expires_at) WHERE (status = ANY (ARRAY['pending'::text, 'working'::text]));


--
-- Name: fixture_triage_claim; Type: INDEX; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE INDEX fixture_triage_claim ON __DEMO_SCHEMA__.triage_rehearsal_runs USING btree (created_at, id) WHERE (status = ANY (ARRAY['pending'::text, 'working'::text]));


--
-- Name: fixture_triage_expiry; Type: INDEX; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE INDEX fixture_triage_expiry ON __DEMO_SCHEMA__.triage_rehearsal_runs USING btree (expires_at, created_at, id) WHERE (status <> 'stale'::text);


--
-- Name: issue_notes_issue; Type: INDEX; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE INDEX issue_notes_issue ON __DEMO_SCHEMA__.issue_notes USING btree (issue_id);


--
-- Name: issue_relationships_target; Type: INDEX; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE INDEX issue_relationships_target ON __DEMO_SCHEMA__.issue_relationships USING btree (target_issue_id);


--
-- Name: project_categories_lookup; Type: INDEX; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE INDEX project_categories_lookup ON __DEMO_SCHEMA__.project_categories USING btree (project_id);


--
-- Name: workspace_named_filters_scope; Type: INDEX; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE INDEX workspace_named_filters_scope ON __DEMO_SCHEMA__.workspace_named_filters USING btree (scope, owner_id);


--
-- Name: issue_rehearsal_source_attachments fixture_do_not_rebind_removed_attachment_source; Type: TRIGGER; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TRIGGER fixture_do_not_rebind_removed_attachment_source BEFORE INSERT ON __DEMO_SCHEMA__.issue_rehearsal_source_attachments FOR EACH ROW EXECUTE FUNCTION __DEMO_SCHEMA__.fixture_do_not_rebind_removed_attachment_source();


--
-- Name: issue_rehearsal_attachments fixture_do_not_recreate_removed_attachment; Type: TRIGGER; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TRIGGER fixture_do_not_recreate_removed_attachment BEFORE INSERT ON __DEMO_SCHEMA__.issue_rehearsal_attachments FOR EACH ROW EXECUTE FUNCTION __DEMO_SCHEMA__.fixture_do_not_recreate_removed_attachment();


--
-- Name: project_categories fixture_report_category_authority_gate; Type: TRIGGER; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TRIGGER fixture_report_category_authority_gate BEFORE INSERT OR DELETE OR UPDATE OR TRUNCATE ON __DEMO_SCHEMA__.project_categories FOR EACH STATEMENT EXECUTE FUNCTION __DEMO_SCHEMA__.fixture_report_authority_gate();


--
-- Name: project_members fixture_report_member_authority_gate; Type: TRIGGER; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TRIGGER fixture_report_member_authority_gate BEFORE INSERT OR DELETE OR UPDATE OR TRUNCATE ON __DEMO_SCHEMA__.project_members FOR EACH STATEMENT EXECUTE FUNCTION __DEMO_SCHEMA__.fixture_report_authority_gate();


--
-- Name: report_rehearsal_project_parents fixture_report_parent_authority_gate; Type: TRIGGER; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TRIGGER fixture_report_parent_authority_gate BEFORE INSERT OR DELETE OR UPDATE OR TRUNCATE ON __DEMO_SCHEMA__.report_rehearsal_project_parents FOR EACH STATEMENT EXECUTE FUNCTION __DEMO_SCHEMA__.fixture_report_authority_gate();


--
-- Name: projects fixture_report_project_authority_gate; Type: TRIGGER; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TRIGGER fixture_report_project_authority_gate BEFORE INSERT OR DELETE OR UPDATE OR TRUNCATE ON __DEMO_SCHEMA__.projects FOR EACH STATEMENT EXECUTE FUNCTION __DEMO_SCHEMA__.fixture_report_authority_gate();


--
-- Name: triage_rehearsal_projects fixture_triage_policy_version; Type: TRIGGER; Schema: __DEMO_SCHEMA__; Owner: -
--

CREATE TRIGGER fixture_triage_policy_version BEFORE UPDATE OF enabled, version ON __DEMO_SCHEMA__.triage_rehearsal_projects FOR EACH ROW EXECUTE FUNCTION __DEMO_SCHEMA__.fixture_triage_policy_version();


--
-- Name: issue_custom_filter_fields issue_custom_filter_fields_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_custom_filter_fields
    ADD CONSTRAINT issue_custom_filter_fields_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.projects(id);


--
-- Name: issue_custom_filter_values issue_custom_filter_values_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_custom_filter_values
    ADD CONSTRAINT issue_custom_filter_values_issue_id_fkey FOREIGN KEY (issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_history issue_history_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_history
    ADD CONSTRAINT issue_history_issue_id_fkey FOREIGN KEY (issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_monitors issue_monitors_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_monitors
    ADD CONSTRAINT issue_monitors_issue_id_fkey FOREIGN KEY (issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_notes issue_notes_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_notes
    ADD CONSTRAINT issue_notes_issue_id_fkey FOREIGN KEY (issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_rehearsal_attachment_activity issue_rehearsal_attachment_activity_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachment_activity
    ADD CONSTRAINT issue_rehearsal_attachment_activity_issue_id_fkey FOREIGN KEY (issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_rehearsal_attachment_activity issue_rehearsal_attachment_activity_issue_id_note_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachment_activity
    ADD CONSTRAINT issue_rehearsal_attachment_activity_issue_id_note_id_fkey FOREIGN KEY (issue_id, note_id) REFERENCES __DEMO_SCHEMA__.issue_notes(issue_id, id);


--
-- Name: issue_rehearsal_attachment_policy issue_rehearsal_attachment_policy_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachment_policy
    ADD CONSTRAINT issue_rehearsal_attachment_policy_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.projects(id);


--
-- Name: issue_rehearsal_attachment_receipts issue_rehearsal_attachment_receipts_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachment_receipts
    ADD CONSTRAINT issue_rehearsal_attachment_receipts_issue_id_fkey FOREIGN KEY (issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_rehearsal_attachment_removals issue_rehearsal_attachment_removals_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachment_removals
    ADD CONSTRAINT issue_rehearsal_attachment_removals_issue_id_fkey FOREIGN KEY (issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_rehearsal_attachment_removals issue_rehearsal_attachment_removals_issue_id_note_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachment_removals
    ADD CONSTRAINT issue_rehearsal_attachment_removals_issue_id_note_id_fkey FOREIGN KEY (issue_id, note_id) REFERENCES __DEMO_SCHEMA__.issue_notes(issue_id, id);


--
-- Name: issue_rehearsal_attachments issue_rehearsal_attachments_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachments
    ADD CONSTRAINT issue_rehearsal_attachments_issue_id_fkey FOREIGN KEY (issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_rehearsal_attachments issue_rehearsal_attachments_note_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_attachments
    ADD CONSTRAINT issue_rehearsal_attachments_note_id_fkey FOREIGN KEY (note_id) REFERENCES __DEMO_SCHEMA__.issue_notes(id);


--
-- Name: issue_rehearsal_note_activity issue_rehearsal_note_activity_issue_id_note_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_activity
    ADD CONSTRAINT issue_rehearsal_note_activity_issue_id_note_id_fkey FOREIGN KEY (issue_id, note_id) REFERENCES __DEMO_SCHEMA__.issue_notes(issue_id, id);


--
-- Name: issue_rehearsal_note_deletions issue_rehearsal_note_deletions_issue_id_note_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_deletions
    ADD CONSTRAINT issue_rehearsal_note_deletions_issue_id_note_id_fkey FOREIGN KEY (issue_id, note_id) REFERENCES __DEMO_SCHEMA__.issue_notes(issue_id, id);


--
-- Name: issue_rehearsal_note_policy issue_rehearsal_note_policy_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_policy
    ADD CONSTRAINT issue_rehearsal_note_policy_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.projects(id);


--
-- Name: issue_rehearsal_note_receipts issue_rehearsal_note_receipts_issue_id_note_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_receipts
    ADD CONSTRAINT issue_rehearsal_note_receipts_issue_id_note_id_fkey FOREIGN KEY (issue_id, note_id) REFERENCES __DEMO_SCHEMA__.issue_notes(issue_id, id);


--
-- Name: issue_rehearsal_note_revisions issue_rehearsal_note_revisions_issue_id_note_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_revisions
    ADD CONSTRAINT issue_rehearsal_note_revisions_issue_id_note_id_fkey FOREIGN KEY (issue_id, note_id) REFERENCES __DEMO_SCHEMA__.issue_notes(issue_id, id);


--
-- Name: issue_rehearsal_note_visibility issue_rehearsal_note_visibility_issue_id_note_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_note_visibility
    ADD CONSTRAINT issue_rehearsal_note_visibility_issue_id_note_id_fkey FOREIGN KEY (issue_id, note_id) REFERENCES __DEMO_SCHEMA__.issue_notes(issue_id, id);


--
-- Name: issue_rehearsal_relationship_history issue_rehearsal_relationship_history_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_relationship_history
    ADD CONSTRAINT issue_rehearsal_relationship_history_issue_id_fkey FOREIGN KEY (issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_rehearsal_relationship_history issue_rehearsal_relationship_history_peer_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_relationship_history
    ADD CONSTRAINT issue_rehearsal_relationship_history_peer_issue_id_fkey FOREIGN KEY (peer_issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_rehearsal_relationship_policy issue_rehearsal_relationship_policy_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_relationship_policy
    ADD CONSTRAINT issue_rehearsal_relationship_policy_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.projects(id);


--
-- Name: issue_rehearsal_source_actors issue_rehearsal_source_actors_actor_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_actors
    ADD CONSTRAINT issue_rehearsal_source_actors_actor_id_fkey FOREIGN KEY (actor_id) REFERENCES __DEMO_SCHEMA__.issue_rehearsal_actor_labels(actor_id);


--
-- Name: issue_rehearsal_source_attachments issue_rehearsal_source_attachments_attachment_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_attachments
    ADD CONSTRAINT issue_rehearsal_source_attachments_attachment_id_fkey FOREIGN KEY (attachment_id) REFERENCES __DEMO_SCHEMA__.issue_rehearsal_attachments(id);


--
-- Name: issue_rehearsal_source_events issue_rehearsal_source_events_history_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_events
    ADD CONSTRAINT issue_rehearsal_source_events_history_id_fkey FOREIGN KEY (history_id) REFERENCES __DEMO_SCHEMA__.issue_history(id);


--
-- Name: issue_rehearsal_source_events issue_rehearsal_source_events_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_events
    ADD CONSTRAINT issue_rehearsal_source_events_issue_id_fkey FOREIGN KEY (issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_rehearsal_source_notes issue_rehearsal_source_notes_note_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_source_notes
    ADD CONSTRAINT issue_rehearsal_source_notes_note_id_fkey FOREIGN KEY (note_id) REFERENCES __DEMO_SCHEMA__.issue_notes(id);


--
-- Name: issue_rehearsal_text_profiles issue_rehearsal_text_profiles_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_rehearsal_text_profiles
    ADD CONSTRAINT issue_rehearsal_text_profiles_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.projects(id);


--
-- Name: issue_relationships issue_relationships_source_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_relationships
    ADD CONSTRAINT issue_relationships_source_issue_id_fkey FOREIGN KEY (source_issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_relationships issue_relationships_target_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_relationships
    ADD CONSTRAINT issue_relationships_target_issue_id_fkey FOREIGN KEY (target_issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_submission_receipts issue_submission_receipts_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_submission_receipts
    ADD CONSTRAINT issue_submission_receipts_issue_id_fkey FOREIGN KEY (issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_tag_links issue_tag_links_issue_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_tag_links
    ADD CONSTRAINT issue_tag_links_issue_id_fkey FOREIGN KEY (issue_id) REFERENCES __DEMO_SCHEMA__.issues(id);


--
-- Name: issue_tag_links issue_tag_links_legacy_tag_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.issue_tag_links
    ADD CONSTRAINT issue_tag_links_legacy_tag_id_fkey FOREIGN KEY (legacy_tag_id) REFERENCES __DEMO_SCHEMA__.issue_tags(legacy_tag_id);


--
-- Name: project_categories project_categories_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.project_categories
    ADD CONSTRAINT project_categories_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.projects(id);


--
-- Name: project_issue_read_policies project_issue_read_policies_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.project_issue_read_policies
    ADD CONSTRAINT project_issue_read_policies_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.projects(id);


--
-- Name: project_members project_members_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.project_members
    ADD CONSTRAINT project_members_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.projects(id);


--
-- Name: projects projects_parent_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.projects
    ADD CONSTRAINT projects_parent_project_id_fkey FOREIGN KEY (parent_project_id) REFERENCES __DEMO_SCHEMA__.projects(id);


--
-- Name: report_rehearsal_preferences report_rehearsal_preferences_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.report_rehearsal_preferences
    ADD CONSTRAINT report_rehearsal_preferences_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.projects(id) ON DELETE CASCADE;


--
-- Name: report_rehearsal_project_parents report_rehearsal_project_parents_parent_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.report_rehearsal_project_parents
    ADD CONSTRAINT report_rehearsal_project_parents_parent_id_fkey FOREIGN KEY (parent_id) REFERENCES __DEMO_SCHEMA__.projects(id) ON DELETE CASCADE;


--
-- Name: report_rehearsal_project_parents report_rehearsal_project_parents_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.report_rehearsal_project_parents
    ADD CONSTRAINT report_rehearsal_project_parents_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.projects(id) ON DELETE CASCADE;


--
-- Name: reporting_queue_settings reporting_queue_settings_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.reporting_queue_settings
    ADD CONSTRAINT reporting_queue_settings_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.projects(id);


--
-- Name: triage_rehearsal_decisions triage_rehearsal_decisions_run_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.triage_rehearsal_decisions
    ADD CONSTRAINT triage_rehearsal_decisions_run_id_fkey FOREIGN KEY (run_id) REFERENCES __DEMO_SCHEMA__.triage_rehearsal_runs(id) ON DELETE CASCADE;


--
-- Name: triage_rehearsal_projects triage_rehearsal_projects_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.triage_rehearsal_projects
    ADD CONSTRAINT triage_rehearsal_projects_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.projects(id) ON DELETE CASCADE;


--
-- Name: triage_rehearsal_runs triage_rehearsal_runs_project_id_fkey; Type: FK CONSTRAINT; Schema: __DEMO_SCHEMA__; Owner: -
--

ALTER TABLE ONLY __DEMO_SCHEMA__.triage_rehearsal_runs
    ADD CONSTRAINT triage_rehearsal_runs_project_id_fkey FOREIGN KEY (project_id) REFERENCES __DEMO_SCHEMA__.triage_rehearsal_projects(project_id) ON DELETE CASCADE;


--
-- Name: SCHEMA __DEMO_SCHEMA__; Type: ACL; Schema: -; Owner: -
--

GRANT USAGE ON SCHEMA __DEMO_SCHEMA__ TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_custom_filter_fields; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.issue_custom_filter_fields TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_custom_filter_values; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.issue_custom_filter_values TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_history; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issue_history TO __DEMO_RUNTIME_ROLE__;


--
-- Name: SEQUENCE issue_history_id_seq; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT USAGE ON SEQUENCE __DEMO_SCHEMA__.issue_history_id_seq TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_monitors; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.issue_monitors TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_notes; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issue_notes TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN issue_notes.note; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT UPDATE(note) ON TABLE __DEMO_SCHEMA__.issue_notes TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN issue_notes.visibility; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT UPDATE(visibility) ON TABLE __DEMO_SCHEMA__.issue_notes TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN issue_notes.updated_at; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT UPDATE(updated_at) ON TABLE __DEMO_SCHEMA__.issue_notes TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN issue_notes.note_version; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT UPDATE(note_version) ON TABLE __DEMO_SCHEMA__.issue_notes TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_actor_labels; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_actor_labels TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_attachment_activity; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_attachment_activity TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_attachment_policy; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_attachment_policy TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_attachment_receipts; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_attachment_receipts TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_attachment_removals; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_attachment_removals TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_attachments; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT,DELETE ON TABLE __DEMO_SCHEMA__.issue_rehearsal_attachments TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_note_activity; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_note_activity TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_note_deletions; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_note_deletions TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_note_policy; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_note_policy TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_note_receipts; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_note_receipts TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_note_revisions; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_note_revisions TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_note_visibility; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_note_visibility TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_relationship_history; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_relationship_history TO __DEMO_RUNTIME_ROLE__;


--
-- Name: SEQUENCE issue_rehearsal_relationship_history_id_seq; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT USAGE ON SEQUENCE __DEMO_SCHEMA__.issue_rehearsal_relationship_history_id_seq TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_relationship_policy; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_relationship_policy TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_source_actors; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Name: TABLE issue_rehearsal_source_attachments; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,DELETE ON TABLE __DEMO_SCHEMA__.issue_rehearsal_source_attachments TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_rehearsal_source_events; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Name: TABLE issue_rehearsal_source_notes; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--



--
-- Name: TABLE issue_rehearsal_text_profiles; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.issue_rehearsal_text_profiles TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_relationships; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,DELETE ON TABLE __DEMO_SCHEMA__.issue_relationships TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN issue_relationships.source_issue_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(source_issue_id) ON TABLE __DEMO_SCHEMA__.issue_relationships TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN issue_relationships.target_issue_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(target_issue_id) ON TABLE __DEMO_SCHEMA__.issue_relationships TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN issue_relationships.relationship_type; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(relationship_type),UPDATE(relationship_type) ON TABLE __DEMO_SCHEMA__.issue_relationships TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN issue_relationships.relationship_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(relationship_id) ON TABLE __DEMO_SCHEMA__.issue_relationships TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN issue_relationships.relationship_version; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(relationship_version),UPDATE(relationship_version) ON TABLE __DEMO_SCHEMA__.issue_relationships TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_submission_receipts; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issue_submission_receipts TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_tag_links; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.issue_tag_links TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issue_tags; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.issue_tags TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE issues; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT,INSERT ON TABLE __DEMO_SCHEMA__.issues TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN issues.updated_at; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT UPDATE(updated_at) ON TABLE __DEMO_SCHEMA__.issues TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE legacy_actor_aliases; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.legacy_actor_aliases TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE project_actor_roles; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.project_actor_roles TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE project_categories; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.project_categories TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE project_issue_read_policies; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.project_issue_read_policies TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE project_members; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.project_members TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE projects; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.projects TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE report_rehearsal_preferences; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.report_rehearsal_preferences TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN report_rehearsal_preferences.actor_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(actor_id) ON TABLE __DEMO_SCHEMA__.report_rehearsal_preferences TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN report_rehearsal_preferences.project_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(project_id),UPDATE(project_id) ON TABLE __DEMO_SCHEMA__.report_rehearsal_preferences TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE report_rehearsal_project_parents; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.report_rehearsal_project_parents TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE reporting_queue_settings; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.reporting_queue_settings TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE triage_rehearsal_decisions; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.triage_rehearsal_decisions TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_decisions.run_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(run_id) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_decisions TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_decisions.actor_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(actor_id) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_decisions TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_decisions.original_issue_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(original_issue_id) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_decisions TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_decisions.original_revision; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(original_revision) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_decisions TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_decisions.choice; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(choice) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_decisions TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_decisions.relationship_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(relationship_id) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_decisions TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE triage_rehearsal_projects; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.triage_rehearsal_projects TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_projects.version; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT UPDATE(version) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_projects TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE triage_rehearsal_runs; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_runs.actor_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(actor_id) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_runs.project_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(project_id) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_runs.source_issue_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(source_issue_id) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_runs.source_revision; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(source_revision) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_runs.request_key; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(request_key) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_runs.status; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT UPDATE(status) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_runs.policy_version; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(policy_version) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_runs.generation; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT UPDATE(generation) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_runs.lease_until; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT UPDATE(lease_until) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_runs.original_issue_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT UPDATE(original_issue_id) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_runs.original_revision; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT UPDATE(original_revision) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN triage_rehearsal_runs.reason; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT UPDATE(reason) ON TABLE __DEMO_SCHEMA__.triage_rehearsal_runs TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE workspace_filter_policies; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.workspace_filter_policies TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE workspace_named_filters; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.workspace_named_filters TO __DEMO_RUNTIME_ROLE__;


--
-- Name: TABLE workspace_working_filters; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT SELECT ON TABLE __DEMO_SCHEMA__.workspace_working_filters TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN workspace_working_filters.actor_id; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(actor_id) ON TABLE __DEMO_SCHEMA__.workspace_working_filters TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN workspace_working_filters.scope; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(scope) ON TABLE __DEMO_SCHEMA__.workspace_working_filters TO __DEMO_RUNTIME_ROLE__;


--
-- Name: COLUMN workspace_working_filters.filter; Type: ACL; Schema: __DEMO_SCHEMA__; Owner: -
--

GRANT INSERT(filter),UPDATE(filter) ON TABLE __DEMO_SCHEMA__.workspace_working_filters TO __DEMO_RUNTIME_ROLE__;


--
-- PostgreSQL database dump complete
--

\unrestrict MantisSyntheticFullDemoRestore
