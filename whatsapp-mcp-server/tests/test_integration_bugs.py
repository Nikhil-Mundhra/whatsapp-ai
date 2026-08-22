import unittest
import os
import sqlite3
import tempfile
import shutil
from datetime import datetime, timedelta
from unittest.mock import patch, MagicMock

import sys
sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(__file__), '..')))
sys.path.insert(0, os.path.abspath(os.path.join(os.path.dirname(__file__), '..', '..', 'harness')))

import whatsapp
from whatsapp import _parse_sqlite_timestamp, get_message_context, Message, MessageContext
import controller


class TestIntegrationAndSystemBugs(unittest.TestCase):
    def setUp(self):
        self.test_dir = tempfile.mkdtemp()
        self.messages_db = os.path.join(self.test_dir, 'messages.db')
        self.whatsapp_db = os.path.join(self.test_dir, 'whatsapp.db')
        
        # Patch db paths in whatsapp module
        self.orig_msg_db = whatsapp.MESSAGES_DB_PATH
        self.orig_wa_db = whatsapp.WHATSAPP_DB_PATH
        whatsapp.MESSAGES_DB_PATH = self.messages_db
        whatsapp.WHATSAPP_DB_PATH = self.whatsapp_db
        
        # Setup schema
        conn = sqlite3.connect(self.messages_db)
        conn.execute("""
            CREATE TABLE chats (
                jid TEXT PRIMARY KEY,
                name TEXT,
                last_message_time TIMESTAMP
            )
        """)
        conn.execute("""
            CREATE TABLE messages (
                id TEXT PRIMARY KEY,
                chat_jid TEXT,
                sender TEXT,
                content TEXT,
                replied_to TEXT,
                timestamp TIMESTAMP,
                is_from_me BOOLEAN,
                media_type TEXT,
                filename TEXT,
                url TEXT,
                origin TEXT
            )
        """)
        conn.execute("""
            CREATE TABLE poll_votes (
                poll_msg_id TEXT,
                voter_jid TEXT,
                question TEXT,
                selected_options TEXT,
                timestamp TIMESTAMP,
                PRIMARY KEY (poll_msg_id, voter_jid)
            )
        """)
        conn.commit()
        conn.close()

    def tearDown(self):
        whatsapp.MESSAGES_DB_PATH = self.orig_msg_db
        whatsapp.WHATSAPP_DB_PATH = self.orig_wa_db
        shutil.rmtree(self.test_dir)

    def test_timestamp_parser_resilience(self):
        # 1. Standard ISO format
        t1 = _parse_sqlite_timestamp("2026-08-22T14:30:00Z")
        self.assertEqual(t1.year, 2026)
        self.assertEqual(t1.month, 8)
        self.assertEqual(t1.hour, 14)

        # 2. SQLite space format
        t2 = _parse_sqlite_timestamp("2026-08-22 14:30:00")
        self.assertEqual(t2.year, 2026)
        self.assertEqual(t2.second, 0)

        # 3. Subsecond format
        t3 = _parse_sqlite_timestamp("2026-08-22 14:30:00.123456")
        self.assertEqual(t3.microsecond, 123456)

        # 4. Date only
        t4 = _parse_sqlite_timestamp("2026-08-22")
        self.assertEqual(t4.day, 22)

        # 5. Datetime object passthrough
        now = datetime.now()
        self.assertEqual(_parse_sqlite_timestamp(now), now)

        # 6. Empty / None fallback
        self.assertIsInstance(_parse_sqlite_timestamp(None), datetime)

    def test_message_context_strict_chronological_order(self):
        """Verify that get_message_context returns 'before' messages in ascending chronological order."""
        chat_jid = "alice@s.whatsapp.net"
        conn = sqlite3.connect(self.messages_db)
        conn.execute("INSERT INTO chats (jid, name, last_message_time) VALUES (?, ?, ?)",
                     (chat_jid, "Alice", "2026-08-22 12:05:00"))
        
        base_time = datetime(2026, 8, 22, 12, 0, 0)
        
        # Insert 5 sequential messages (t0, t1, t2, t3, t4)
        for i in range(5):
            t = base_time + timedelta(minutes=i)
            conn.execute(
                "INSERT INTO messages (id, chat_jid, sender, content, timestamp, is_from_me, origin) "
                "VALUES (?, ?, ?, ?, ?, ?, ?)",
                (f"msg_{i}", chat_jid, chat_jid, f"Message #{i}", t.strftime("%Y-%m-%d %H:%M:%S"), False, "remote")
            )
        conn.commit()
        conn.close()

        # Get context around msg_2 (target) with 2 before and 2 after
        ctx = get_message_context("msg_2", before=2, after=2)
        
        self.assertEqual(ctx.message.id, "msg_2")
        self.assertEqual(len(ctx.before), 2)
        self.assertEqual(len(ctx.after), 2)
        
        # Verify chronological order: msg_0, then msg_1
        self.assertEqual(ctx.before[0].id, "msg_0", "First before message must be the oldest (msg_0)")
        self.assertEqual(ctx.before[1].id, "msg_1", "Second before message must be msg_1")
        self.assertTrue(ctx.before[0].timestamp < ctx.before[1].timestamp, "Timeline before target must be ascending")
        
        # Verify after messages: msg_3, then msg_4
        self.assertEqual(ctx.after[0].id, "msg_3")
        self.assertEqual(ctx.after[1].id, "msg_4")
        self.assertTrue(ctx.after[0].timestamp < ctx.after[1].timestamp, "Timeline after target must be ascending")

    def test_controller_multi_recipient_state_isolation(self):
        """Verify that controller state properly isolates multiple recipients and prevents cross-talk."""
        state = {"chats": {}}
        
        # Recipient A (Alice) enters polling state
        state_a = controller.get_chat_state(state, "alice_phone")
        state_a["mode"] = "polling"
        state_a["poll_id"] = "poll_alice_123"
        
        # Recipient B (Bob) is still idle
        state_b = controller.get_chat_state(state, "bob_phone")
        self.assertEqual(state_b["mode"], "idle")
        self.assertIsNone(state_b["poll_id"])
        
        # Grant 5 minutes to Alice
        now = datetime(2026, 8, 22, 12, 0, 0)
        with patch("controller.get_poll_vote", return_value="5 minutes"), \
             patch("controller.contact_has_floor", return_value=True), \
             patch("controller.send_reply", return_value=("AI reply to Alice", (True, "OK"))) as mock_reply:
            
            controller.handle_vote(state_a, "Alice", "alice_phone", "qwen3.5-32k", now)
            
            # Alice is now granted
            self.assertEqual(state_a["mode"], "granted")
            self.assertEqual(state_a["grant_kind"], "duration")
            self.assertTrue(controller.is_grant_active(state_a, now + timedelta(minutes=2)))
            
            # Bob is still strictly idle and unaffected
            self.assertEqual(state_b["mode"], "idle")
            self.assertFalse(controller.is_grant_active(state_b, now + timedelta(minutes=2)))
            
            # Verify reply was sent specifically to Alice
            mock_reply.assert_called_once_with("alice_phone", "qwen3.5-32k")


if __name__ == "__main__":
    unittest.main()
