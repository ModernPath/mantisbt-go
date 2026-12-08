BEGIN;
CREATE TABLE fixture_inventory_identity (
    source_instance text PRIMARY KEY,
    source_revision text NOT NULL,
    schema_version integer NOT NULL
);
INSERT INTO fixture_inventory_identity
SELECT 'synthetic-mantis-inventory', '3c2f93d64fee9783154415b1aee99f733818601e', value::integer
FROM mantis_config_table WHERE config_id = 'database_version' AND project_id = 0 AND user_id = 0;

INSERT INTO mantis_user_table
    (id, username, realname, email, password, cookie_string, enabled, protected, access_level, date_created, last_visit)
SELECT actor.id, actor.username, actor.username, actor.username || '@example.invalid', password,
       md5(actor.username) || md5('migration-inventory-' || actor.username),
       actor.enabled, false, actor.access, 1735689600, 1735689600
FROM mantis_user_table
CROSS JOIN (VALUES
    (7401, 'inventory_reporter', true, 25),
    (7402, 'inventory_manager', true, 70),
    (7403, 'inventory_inactive', false, 25)
) AS actor(id, username, enabled, access)
WHERE mantis_user_table.username = 'demo_reporter';

INSERT INTO mantis_project_table (id, name, enabled, status, view_state, description)
VALUES (751, 'Synthetic public project', true, 10, 10, 'Source inventory project'),
       (752, 'Synthetic private project', true, 30, 50, 'Source inventory subproject');
INSERT INTO mantis_project_hierarchy_table (parent_id, child_id, inherit_parent)
VALUES (751, 752, false);
INSERT INTO mantis_project_user_list_table (project_id, user_id, access_level)
VALUES (751, 7401, 25), (751, 7403, 25), (752, 7401, 40), (752, 7402, 70);
INSERT INTO mantis_category_table (id, project_id, user_id, name, status)
VALUES (753, 751, 0, 'Synthetic public category', 1),
       (754, 752, 0, 'Synthetic private category', 1);

INSERT INTO mantis_bug_text_table (id, description, steps_to_reproduce, additional_information)
VALUES (7601, 'Synthetic body with Unicode café', 'First step' || chr(10) || 'Second step', ''),
       (7602, 'Synthetic restricted body', '', 'A separately selected field');
INSERT INTO mantis_bug_table
    (id, project_id, reporter_id, handler_id, bug_text_id, category_id, summary, status, resolution, view_state,
     date_submitted, last_updated, fixed_in_version, target_version)
VALUES (7601, 751, 7401, 0, 7601, 753, 'Synthetic public issue', 10, 10, 10,
        1735689600, 1735689660, '', 'Future milestone'),
       (7602, 752, 7403, 7402, 7602, 754, 'Synthetic private issue', 80, 20, 50,
        1735689602, 1735689662, 'Prior milestone', '');
INSERT INTO mantis_bugnote_text_table (id, note)
VALUES (7711, 'Public synthetic note'), (7712, 'Private synthetic note');
INSERT INTO mantis_bugnote_table
    (id, bug_id, reporter_id, bugnote_text_id, view_state, date_submitted, last_modified)
VALUES (7711, 7601, 7401, 7711, 10, 1735689660, 1735689660),
       (7712, 7602, 7402, 7712, 50, 1735689662, 1735689670);
INSERT INTO mantis_bug_history_table (id, user_id, bug_id, field_name, old_value, new_value, type, date_modified)
VALUES (7821, 7401, 7601, '', '', '', 1, 1735689600),
       (7822, 7403, 7602, '', '', '', 1, 1735689602),
       (7823, 7499, 7602, 'status', '10', '80', 0, 1735689662),
       (7824, 7402, 7602, 'resolution', '10', '20', 0, 1735689662);
INSERT INTO mantis_bug_relationship_table (id, source_bug_id, destination_bug_id, relationship_type)
VALUES (7931, 7602, 7601, 1);
INSERT INTO mantis_bug_monitor_table (bug_id, user_id)
VALUES (7601, 7402), (7602, 7401);

CREATE ROLE fixture_inventory_reader NOLOGIN;
GRANT USAGE ON SCHEMA public TO fixture_inventory_reader;
GRANT fixture_inventory_reader TO mantis_ci;
GRANT SELECT ON fixture_inventory_identity TO fixture_inventory_reader;
GRANT SELECT (id, username, enabled, protected, access_level, date_created)
    ON mantis_user_table TO fixture_inventory_reader;
GRANT SELECT (id, name, enabled, status, view_state, description)
    ON mantis_project_table TO fixture_inventory_reader;
GRANT SELECT (parent_id, child_id, inherit_parent)
    ON mantis_project_hierarchy_table TO fixture_inventory_reader;
GRANT SELECT (project_id, user_id, access_level)
    ON mantis_project_user_list_table TO fixture_inventory_reader;
GRANT SELECT (id, project_id, name, status)
    ON mantis_category_table TO fixture_inventory_reader;
GRANT SELECT (id, project_id, reporter_id, handler_id, bug_text_id, category_id, summary, status, resolution,
              view_state, date_submitted, last_updated, fixed_in_version, target_version)
    ON mantis_bug_table TO fixture_inventory_reader;
GRANT SELECT (id, description, steps_to_reproduce, additional_information)
    ON mantis_bug_text_table TO fixture_inventory_reader;
GRANT SELECT (id, bug_id, reporter_id, bugnote_text_id, view_state, date_submitted, last_modified)
    ON mantis_bugnote_table TO fixture_inventory_reader;
GRANT SELECT (id, note) ON mantis_bugnote_text_table TO fixture_inventory_reader;
GRANT SELECT (id, user_id, bug_id, field_name, old_value, new_value, type, date_modified)
    ON mantis_bug_history_table TO fixture_inventory_reader;
GRANT SELECT (id, source_bug_id, destination_bug_id, relationship_type)
    ON mantis_bug_relationship_table TO fixture_inventory_reader;
GRANT SELECT (bug_id, user_id) ON mantis_bug_monitor_table TO fixture_inventory_reader;
COMMIT;
