BEGIN;
UPDATE fixture_inventory_identity SET source_instance = 'synthetic-mantis-joined-source';

WITH payloads AS (
    SELECT 7811 AS id, 7601 AS issue_id, 0 AS note_id, 7401 AS owner_id,
           'joined-public-issue.txt' AS filename, 'text/plain' AS content_type,
           convert_to('Joined fixture public issue attachment' || chr(10), 'UTF8') AS bytes
    UNION ALL SELECT 7812, 7602, 7712, 7402, 'joined-private-note.png', 'image/png',
           decode('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAusB9Y9I9foAAAAASUVORK5CYII=', 'base64')
)
INSERT INTO mantis_bug_file_table
    (id, bug_id, bugnote_id, user_id, diskfile, filename, filesize, file_type, content, date_added)
SELECT id, issue_id, note_id, owner_id, 'joined-fixture-' || id, filename,
       octet_length(bytes), content_type, bytes, 1735689700 FROM payloads;

WITH payload AS (
    SELECT convert_to('Joined fixture project document' || chr(10), 'UTF8') AS bytes
)
INSERT INTO mantis_project_file_table
    (id, project_id, user_id, diskfile, filename, filesize, file_type, content, date_added)
SELECT 7811, 751, 7402, 'joined-fixture-project-document', 'joined-project-document.txt',
       octet_length(bytes), 'text/plain', bytes, 1735689700 FROM payload;

GRANT SELECT (id, bug_id, bugnote_id, user_id, filename, filesize, file_type, content)
    ON mantis_bug_file_table TO fixture_inventory_reader;
GRANT SELECT (id, project_id, user_id, filename, filesize, file_type, content)
    ON mantis_project_file_table TO fixture_inventory_reader;
COMMIT;
