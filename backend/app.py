from flask import Flask, request, jsonify, render_template
from flask_cors import CORS
from flask_socketio import SocketIO, join_room, leave_room, emit
import sqlite3

app = Flask(__name__, template_folder='../frontend/templates', static_folder='../frontend/static')
CORS(app)
socketio = SocketIO(app, cors_allowed_origins="*")

DB_NAME = 'chat.db'

def init_db():
    with sqlite3.connect(DB_NAME) as conn:
        c = conn.cursor()
        c.execute('''CREATE TABLE IF NOT EXISTS users (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            username TEXT UNIQUE NOT NULL,
            password_hash TEXT NOT NULL
        )''')
        c.execute('''CREATE TABLE IF NOT EXISTS messages (
            id INTEGER PRIMARY KEY AUTOINCREMENT,
            room TEXT NOT NULL,
            username TEXT NOT NULL,
            content TEXT NOT NULL,
            timestamp TEXT NOT NULL
        )''')
        conn.commit()

init_db()

@app.route("/register", methods=["POST"])
def register():
    data = request.json
    username = data["username"]
    password = data["password"]

    conn = sqlite3.connect("chat.db")
    c = conn.cursor()
    c.execute("SELECT * FROM users WHERE username = ?", (username,))
    if c.fetchone():
        conn.close()
        return jsonify({"success": False, "message": "Username already exists"})

    c.execute("INSERT INTO users (username, password_hash) VALUES (?, ?)", (username, password))
    conn.commit()
    conn.close()
    return jsonify({"success": True})

@app.route('/login', methods=['POST'])
def login():
    data = request.json
    username = data.get('username')
    password = data.get('password')
    with sqlite3.connect(DB_NAME) as conn:
        c = conn.cursor()
        c.execute("SELECT password_hash FROM users WHERE username = ?", (username,))
        row = c.fetchone()
        if row and row[0]== password:
            return jsonify({"success": True, "message": "Login successful!"})
        else:
            return jsonify({"success": False, "message": "Invalid credentials."})

@app.route('/history/<room>')
def history(room):
    with sqlite3.connect(DB_NAME) as conn:
        c = conn.cursor()
        c.execute("SELECT username, content, timestamp FROM messages WHERE room = ? ORDER BY id ASC", (room,))
        rows = c.fetchall()
    messages = []
    for row in rows:
        messages.append({
            "username": row[0],
            "content": row[1],
            "timestamp": row[2]
        })

    return jsonify({"success": True, "messages": messages})

@app.route('/')
def serve_index():
    return render_template('index.html')

rooms = {}

# Add this global tracker
user_sessions = {}  # { sid: { 'username': encrypted_username, 'room': room } }

@socketio.on('join')
def handle_join(data):
    username = data['username']  # encrypted
    room = data['room']
    join_room(room)

    # Track user by socket session ID
    user_sessions[request.sid] = {'username': username, 'room': room}

    # Add to your room tracking as you already do
    if room not in rooms:
        rooms[room] = []
    if username not in rooms[room]:
        rooms[room].append(username)

    emit('user_list', {'users': rooms[room]}, room=room)

@socketio.on('disconnect')
def handle_disconnect():
    sid = request.sid
    user_info = user_sessions.pop(sid, None)  # remove and get user

    if user_info:
        username = user_info['username']  # encrypted
        room = user_info['room']

        if room in rooms and username in rooms[room]:
            rooms[room].remove(username)
            emit('user_list', {'users': rooms[room]}, room=room)

@socketio.on('leave')
def handle_leave(data):
    username = data['username']  # encrypted
    room = data['room']

    leave_room(room)

    if room in rooms and username in rooms[room]:
        rooms[room].remove(username)

    # Clean from user_sessions if this socket is leaving explicitly
    if request.sid in user_sessions:
        user_sessions.pop(request.sid)

    emit('user_list', {'users': rooms[room]}, room=room)

@socketio.on('message')
def handle_message(data):
    msg = data['msg']
    username = data['username']
    room = data['room']
    timestamp = data['timestamp']
    with sqlite3.connect(DB_NAME) as conn:
        c = conn.cursor()
        c.execute("INSERT INTO messages (room, username, content, timestamp) VALUES (?, ?, ?, ?)", (room, username, msg, timestamp))
        conn.commit()
    emit('message', {'msg': msg, 'username': username, 'timestamp': timestamp}, room=room)

@app.route('/clear_history', methods=['POST'])
def clear_history():
    data = request.json
    room = data.get('room')
    with sqlite3.connect(DB_NAME) as conn:
        c = conn.cursor()
        c.execute("DELETE FROM messages WHERE room = ?", (room,))
        conn.commit()

    # Force logout all users in this room
    socketio.emit('force_logout', {'room': room}, room=room)

    return jsonify({"success": True, "message": "Chat history cleared."})

if __name__ == '__main__':
    socketio.run(app, debug=True)