-- 0025_drop_subjectless_count_questions.sql
-- watch_count rows created before 0024's subject-storing fix carry no
-- media_id: their "How many people watched this?" has no referent, and
-- NewQuestion re-serves an unanswered question as-is, so such a card
-- would keep blocking the deal loop. Unanswered subjectless rows are
-- unanswerable trivia: drop them so a well-formed card deals next.
-- Answered subjectless rows are history and stay.
DELETE FROM questions
 WHERE question_type = 'watch_count'
   AND media_id IS NULL
   AND answered_at IS NULL;